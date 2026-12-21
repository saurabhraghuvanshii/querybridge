package embed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
)

func cosine(a, b []float32) float64 {
	var dot float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
	}
	return dot
}

func TestLocalIsDeterministicAndSpellingAware(t *testing.T) {
	texts := []string{"cancelled orders", "canceled order", "warehouse shelf", "???", ""}
	a, err := Local{}.Embed(context.Background(), texts)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Local{}.Embed(context.Background(), texts)
	if err := Check(a, len(texts), localDimensions); err != nil {
		t.Fatal(err)
	}
	for i := range a {
		if cosine(a[i], b[i]) < 0.9999 {
			t.Fatalf("text %d is not deterministic", i)
		}
	}
	if near, far := cosine(a[0], a[1]), cosine(a[0], a[2]); near < far+0.2 {
		t.Fatalf("near=%.2f far=%.2f", near, far)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (Local{}).Embed(ctx, texts); llm.AsError(err).Kind != llm.KindCanceled {
		t.Fatalf("canceled: %v", err)
	}
}

func TestCheckRejectsUnusableVectors(t *testing.T) {
	nan := float32(math.NaN())
	inf := float32(math.Inf(1))
	for name, vecs := range map[string][][]float32{
		"count": {{1, 0}}, "dims": {{1, 0}, {1}}, "zero": {{1, 0}, {0, 0}}, "nan": {{1, 0}, {nan, 1}}, "inf": {{1, 0}, {inf, 1}},
	} {
		if err := Check(vecs, 2, 2); err == nil || llm.AsError(err).Retryable() {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func server(t *testing.T, h http.HandlerFunc) *OpenAI {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return NewOpenAI(OpenAIConfig{BaseURL: s.URL + "/v1/", Model: "m", Dimensions: 2, APIKey: "planted-key"})
}

func TestOpenAIRequestAndReordering(t *testing.T) {
	o := server(t, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Model string   `json:"model"`
			Input []string `json:"input"`
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &in)
		if r.Method != "POST" || r.URL.Path != "/v1/embeddings" || r.Header.Get("Authorization") != "Bearer planted-key" ||
			in.Model != "m" || len(in.Input) != 2 {
			t.Errorf("request %s %s %s", r.Method, r.URL.Path, b)
		}
		_, _ = fmt.Fprint(w, `{"data":[{"index":1,"embedding":[0,1]},{"index":0,"embedding":[1,0]}]}`)
	})
	v, err := o.Embed(context.Background(), []string{"a", "b"})
	if err != nil || v[0][0] != 1 || v[1][1] != 1 {
		t.Fatalf("%v %v", v, err)
	}
	if o.ID() != "openai:m:2" {
		t.Fatal(o.ID())
	}
}

func TestOpenAIFailuresAreClassified(t *testing.T) {
	cases := []struct {
		name, body string
		status     int
		kind       llm.Kind
	}{
		{"rate limit", "secret input echoed", 429, llm.KindRateLimited},
		{"outage", "secret input echoed", 503, llm.KindUnavailable},
		{"bad key", "secret input echoed", 401, llm.KindMisconfigured},
		{"redirect", "", 307, llm.KindMisconfigured},
		{"not json", "<html>secret", 200, llm.KindMisconfigured},
		{"too few", `{"data":[]}`, 200, llm.KindMisconfigured},
		{"no index", `{"data":[{"embedding":[1,0]}]}`, 200, llm.KindMisconfigured},
		{"bad index", `{"data":[{"index":7,"embedding":[1,0]}]}`, 200, llm.KindMisconfigured},
		{"no vector", `{"data":[{"index":0}]}`, 200, llm.KindMisconfigured},
		{"wrong dimensions", `{"data":[{"index":0,"embedding":[1,0,0]}]}`, 200, llm.KindMisconfigured},
		{"zero vector", `{"data":[{"index":0,"embedding":[0,0]}]}`, 200, llm.KindMisconfigured},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := server(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/embeddings" {
					t.Error("followed a redirect")
				}
				w.Header().Set("Location", "/elsewhere")
				w.Header().Set("Retry-After", "2")
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, tc.body)
			})
			_, err := o.Embed(context.Background(), []string{"x"})
			le, ok := errors.AsType[*llm.Error](err)
			if !ok || le.Kind != tc.kind {
				t.Fatalf("got %v", err)
			}
			if tc.status == 429 && le.RetryAfter != 2*time.Second {
				t.Fatalf("retry after %v", le.RetryAfter)
			}
			if s := err.Error(); strings.Contains(s, "secret") || strings.Contains(s, "planted-key") {
				t.Fatalf("error leaks: %s", s)
			}
		})
	}
}

func TestOpenAITimeoutAndConnectionFailure(t *testing.T) {
	o := server(t, func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // the server only notices the disconnect once the body is read
		<-r.Context().Done()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if _, err := o.Embed(ctx, []string{"x"}); llm.AsError(err).Kind != llm.KindTimeout {
		t.Fatalf("timeout: %v", err)
	}
	dead := NewOpenAI(OpenAIConfig{BaseURL: "http://127.0.0.1:1/v1", Model: "m", Dimensions: 2})
	if _, err := dead.Embed(context.Background(), []string{"x"}); llm.AsError(err).Kind != llm.KindUnavailable {
		t.Fatalf("refused: %v", err)
	}
}
