package embed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
)

const (
	openAIBatch       = 64
	maxResponseBytes  = 64 << 20
	maxRetryAfterSecs = 3600
)

// OpenAIConfig configures the OpenAI-compatible adapter.
type OpenAIConfig struct {
	// BaseURL is the API root that has /embeddings below it, e.g.
	// "http://127.0.0.1:11434/v1" (Ollama).
	BaseURL string
	Model   string
	// Dimensions is the vector size the model returns. It is checked, not
	// requested: not every server accepts a dimensions parameter.
	Dimensions int
	// APIKey is optional (local servers usually need none). It is sent as a
	// bearer token and never logged.
	APIKey string
	// External is true when BaseURL is not on this host.
	External bool
}

// OpenAI calls any server that implements POST {base}/embeddings in the
// OpenAI format (Ollama, vLLM, text-embeddings-inference, OpenAI, ...).
type OpenAI struct {
	c    OpenAIConfig
	http *http.Client
}

// NewOpenAI returns an adapter. Redirects are not followed, so texts and
// the API key only ever go to the configured host.
func NewOpenAI(c OpenAIConfig) *OpenAI {
	c.BaseURL = strings.TrimRight(c.BaseURL, "/")
	return &OpenAI{c: c, http: &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// ID implements Embedder.
func (o *OpenAI) ID() string { return "openai:" + o.c.Model + ":" + strconv.Itoa(o.c.Dimensions) }

// External implements Embedder.
func (o *OpenAI) External() bool { return o.c.External }

// BatchSize implements Embedder.
func (*OpenAI) BatchSize() int { return openAIBatch }

// Embed implements Embedder. It makes exactly one request; the caller owns
// retries and deadlines.
func (o *OpenAI) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	body, err := json.Marshal(map[string]any{"model": o.c.Model, "input": texts, "encoding_format": "float"})
	if err != nil {
		return nil, &llm.Error{Kind: llm.KindMisconfigured, Err: err}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.c.BaseURL+"/embeddings", bytes.NewReader(body))
	if err != nil {
		return nil, &llm.Error{Kind: llm.KindMisconfigured, Err: errors.New("embeddings: invalid base URL")}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if o.c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+o.c.APIKey)
	}
	resp, err := o.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, llm.AsError(ctx.Err())
		}
		return nil, llm.AsError(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		// The body is not included in the error: servers echo inputs.
		return nil, statusError(resp)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, llm.AsError(err)
	}
	if len(raw) > maxResponseBytes {
		return nil, invalid("response exceeds %d bytes", maxResponseBytes)
	}
	var out struct {
		Data []struct {
			Index     *int      `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, invalid("response is not in the OpenAI embeddings format")
	}
	if len(out.Data) != len(texts) {
		return nil, invalid("expected %d vectors, got %d", len(texts), len(out.Data))
	}
	vecs := make([][]float32, len(texts))
	for _, d := range out.Data {
		// Order comes from index, never from position: a mix-up would
		// attach vectors to the wrong text.
		if d.Index == nil || *d.Index < 0 || *d.Index >= len(vecs) || vecs[*d.Index] != nil {
			return nil, invalid("missing, duplicate or out-of-range index")
		}
		vecs[*d.Index] = d.Embedding
		if d.Embedding == nil {
			return nil, invalid("vector %d is missing", *d.Index)
		}
	}
	if err := Check(vecs, len(texts), o.c.Dimensions); err != nil {
		return nil, err
	}
	return vecs, nil
}

func statusError(resp *http.Response) error {
	e := &llm.Error{Kind: llm.KindMisconfigured, Status: resp.StatusCode, Err: fmt.Errorf("embeddings request failed")}
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		e.Kind = llm.KindRateLimited
	case resp.StatusCode == http.StatusRequestTimeout || resp.StatusCode >= 500:
		e.Kind = llm.KindUnavailable
	}
	if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 && s <= maxRetryAfterSecs {
		e.RetryAfter = time.Duration(s) * time.Second
	}
	return e
}
