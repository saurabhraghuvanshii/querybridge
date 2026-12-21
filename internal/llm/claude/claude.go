// Package claude is the Anthropic (Claude) llm.Provider, built on the
// official Go SDK. It sends the system prompt as a cached block, asks for
// JSON that follows the caller's output schema (structured outputs) and
// enables server-side refusal fallbacks. SDK-level retries are disabled:
// the intent pipeline owns retries so that budgets and deadlines are the
// same for every provider.
//
// Credentials are resolved by the SDK (ANTHROPIC_API_KEY, or a profile from
// `ant auth login`); this package never reads, logs or returns them.
package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	anthropic "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
)

// ProviderName is the Name of Provider.
const ProviderName = "anthropic"

// DefaultModel is used when Config.Model is empty.
const DefaultModel = "claude-opus-5-5"

// Efforts accepted by Config.Effort.
var Efforts = []string{"low", "medium", "high", "xhigh", "max"}

// Config configures Provider.
type Config struct {
	Model     string
	MaxTokens int
	// Effort is the output_config.effort level; empty leaves the API default.
	Effort string
	// BaseURL overrides the API endpoint (tests, gateways). Empty uses the
	// SDK default.
	BaseURL string
	// HTTPClient overrides the HTTP client (tests).
	HTTPClient *http.Client
	// APIKey, when set, is used instead of the SDK's credential resolution
	// (tests).
	APIKey string
}

// Provider calls the Claude Messages API.
type Provider struct {
	client anthropic.Client
	cfg    Config
}

// New returns a Provider. It does not contact the API.
func New(cfg Config) *Provider {
	if cfg.Model == "" {
		cfg.Model = DefaultModel
	}
	// The SDK would trace through the process's global OpenTelemetry setup,
	// and a variable can make it record prompts. The gateway has its own spans.
	opts := []option.RequestOption{option.WithMaxRetries(0), option.WithoutOpenTelemetry(), option.WithOpenTelemetryPropagation(false)}
	if cfg.BaseURL != "" {
		opts = append(opts, option.WithBaseURL(cfg.BaseURL))
	}
	if cfg.HTTPClient != nil {
		opts = append(opts, option.WithHTTPClient(cfg.HTTPClient))
	}
	if cfg.APIKey != "" {
		opts = append(opts, option.WithAPIKey(cfg.APIKey))
	}
	return &Provider{client: anthropic.NewClient(opts...), cfg: cfg}
}

// Name implements llm.Provider.
func (*Provider) Name() string { return ProviderName }

// Model implements llm.Provider.
func (p *Provider) Model() string { return p.cfg.Model }

// External implements llm.Provider: requests go to Anthropic.
func (*Provider) External() bool { return true }

// Complete implements llm.Provider.
func (p *Provider) Complete(ctx context.Context, req llm.Request) (llm.Response, error) {
	params := anthropic.BetaMessageNewParams{
		Model:     p.cfg.Model,
		MaxTokens: int64(req.MaxTokens),
		System: []anthropic.BetaTextBlockParam{{
			Text:         req.System,
			CacheControl: anthropic.NewBetaCacheControlEphemeralParam(),
		}},
		Messages: make([]anthropic.BetaMessageParam, 0, len(req.Messages)),
		// A refusal is re-served by a fallback model chosen by the API;
		// a refusal that survives it is reported as llm.KindRefused.
		Fallbacks: anthropic.BetaFallbacksParamOfDefault(),
		Betas:     []anthropic.AnthropicBeta{anthropic.AnthropicBetaServerSideFallback2026_07_01},
	}
	if p.cfg.Effort != "" {
		params.OutputConfig.Effort = anthropic.BetaOutputConfigEffort(p.cfg.Effort)
	}
	if len(req.OutputSchema) > 0 {
		var schema map[string]any
		if err := json.Unmarshal(req.OutputSchema, &schema); err != nil {
			return llm.Response{}, &llm.Error{Kind: llm.KindMisconfigured, Err: fmt.Errorf("output schema: %w", err)}
		}
		params.OutputConfig.Format = anthropic.BetaJSONOutputFormatParam{Schema: schema}
	}
	for _, m := range req.Messages {
		block := anthropic.NewBetaTextBlock(m.Text)
		if m.Role == llm.RoleAssistant {
			params.Messages = append(params.Messages, anthropic.BetaMessageParam{
				OfAssistant: &anthropic.BetaAssistantMessageParam{Content: []anthropic.BetaContentBlockParamUnion{block}},
			})
			continue
		}
		params.Messages = append(params.Messages, anthropic.NewBetaUserMessage(block))
	}

	msg, err := p.client.Beta.Messages.New(ctx, params)
	if err != nil {
		return llm.Response{}, classify(ctx, err)
	}
	switch msg.StopReason {
	case anthropic.BetaStopReasonRefusal:
		return llm.Response{}, &llm.Error{Kind: llm.KindRefused, Err: errors.New("model declined the request")}
	case anthropic.BetaStopReasonMaxTokens:
		return llm.Response{}, &llm.Error{Kind: llm.KindTruncated, Err: errors.New("response reached max_tokens")}
	}
	var text strings.Builder
	for _, block := range msg.Content {
		if t, ok := block.AsAny().(anthropic.BetaTextBlock); ok {
			text.WriteString(t.Text)
		}
	}
	return llm.Response{
		Text:  text.String(),
		Model: string(msg.Model),
		Usage: llm.Usage{
			InputTokens:      msg.Usage.InputTokens,
			OutputTokens:     msg.Usage.OutputTokens,
			CacheReadTokens:  msg.Usage.CacheReadInputTokens,
			CacheWriteTokens: msg.Usage.CacheCreationInputTokens,
		},
	}, nil
}

// classify maps SDK and transport errors to llm.Error kinds. The SDK error
// text can contain the API's message, never the request body; it is kept
// for logs only.
func classify(ctx context.Context, err error) *llm.Error {
	if ctx.Err() != nil {
		return llm.AsError(ctx.Err())
	}
	apierr, ok := errors.AsType[*anthropic.Error](err)
	if !ok {
		return llm.AsError(err)
	}
	e := &llm.Error{Status: apierr.StatusCode, Err: fmt.Errorf("anthropic API error %d (%s)", apierr.StatusCode, apierr.Type())}
	switch {
	case apierr.StatusCode == http.StatusTooManyRequests:
		e.Kind = llm.KindRateLimited
	case apierr.StatusCode == http.StatusRequestTimeout:
		e.Kind = llm.KindTimeout
	case apierr.StatusCode >= 500:
		e.Kind = llm.KindUnavailable
	default:
		e.Kind = llm.KindMisconfigured
	}
	if apierr.Response != nil {
		e.RetryAfter = retryAfter(apierr.Response.Header.Get("Retry-After"))
	}
	return e
}

// retryAfter parses a Retry-After header in seconds (the form the API
// sends); anything else is ignored.
func retryAfter(v string) time.Duration {
	s, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil || s <= 0 || s > 3600 {
		return 0
	}
	return time.Duration(s * float64(time.Second))
}
