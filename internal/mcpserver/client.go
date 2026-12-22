package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/buildinfo"
)

// maxResponseBytes bounds what is read from the gateway. A schema can be
// larger than any other answer.
const maxResponseBytes = 16 << 20

// client calls the gateway's /v1 API as one fixed principal.
type client struct {
	base string
	http *http.Client
	c    Config
}

func newClient(c Config) *client {
	return &client{base: strings.TrimRight(c.GatewayURL, "/"), c: c, http: &http.Client{
		Timeout: c.Timeout,
		// A redirect would carry the key and the principal somewhere else.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// checkGatewayURL refuses addresses to which the API key would travel in
// cleartext.
func checkGatewayURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("must be an http(s) URL without credentials, query or fragment")
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if ip := net.ParseIP(u.Hostname()); u.Hostname() == "localhost" || ip != nil && ip.IsLoopback() {
			return nil
		}
		return errors.New("http is only allowed for loopback hosts; use https")
	}
	return errors.New("scheme must be https")
}

// toolError is a failure the calling model reads. It never contains the
// gateway's address or anything of the key.
type toolError struct {
	Code              string            `json:"code"`
	Message           string            `json:"message"`
	Details           []apierror.Detail `json:"details,omitempty"`
	RequestID         string            `json:"request_id,omitempty"`
	RetryAfterSeconds string            `json:"retry_after_seconds,omitempty"`
}

func (e *toolError) Error() string {
	b, _ := json.Marshal(map[string]*toolError{"error": e})
	return string(b)
}

const (
	codeUnreachable = "gateway_unreachable"
	codeTooLarge    = "response_too_large"
)

// call sends in (nil for none) and decodes the answer into out.
func (c *client) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("mcp: encode request: %w", err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return &toolError{Code: codeUnreachable, Message: "the gateway cannot be called"}
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+c.c.APIKey)
	req.Header.Set("QB-Tenant", c.c.Tenant)
	req.Header.Set("QB-Subject", c.c.Subject)
	if len(c.c.Roles) > 0 {
		req.Header.Set("QB-Roles", strings.Join(c.c.Roles, ","))
	}
	req.Header.Set("QB-API-Version", "1")
	req.Header.Set("User-Agent", "querybridge-mcp/"+buildinfo.Version)

	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &toolError{Code: codeUnreachable, Message: "the gateway did not answer"}
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return &toolError{Code: codeUnreachable, Message: "the gateway's answer was cut off"}
	}
	if len(raw) > maxResponseBytes {
		return &toolError{Code: codeTooLarge, Message: "the gateway's answer is too large"}
	}
	if resp.StatusCode/100 != 2 {
		return failure(resp, raw)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return &toolError{Code: codeUnreachable, Message: "the gateway's answer is not valid; is this a QueryBridge gateway?"}
	}
	return nil
}

func failure(resp *http.Response, raw []byte) error {
	var env struct {
		Error struct {
			Code      string            `json:"code"`
			Message   string            `json:"message"`
			RequestID string            `json:"request_id"`
			Details   []apierror.Detail `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &env) != nil || env.Error.Code == "" { // a proxy, for example
		return &toolError{Code: codeUnreachable, Message: fmt.Sprintf("unexpected answer with HTTP status %d", resp.StatusCode)}
	}
	return &toolError{Code: env.Error.Code, Message: env.Error.Message, Details: env.Error.Details,
		RequestID: env.Error.RequestID, RetryAfterSeconds: resp.Header.Get("Retry-After")}
}
