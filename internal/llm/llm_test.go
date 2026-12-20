package llm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAsError(t *testing.T) {
	cases := []struct {
		err  error
		kind Kind
	}{
		{context.DeadlineExceeded, KindTimeout},
		{fmt.Errorf("wrapped: %w", context.Canceled), KindCanceled},
		{errors.New("connection reset"), KindUnavailable},
		{fmt.Errorf("x: %w", &Error{Kind: KindRefused}), KindRefused},
	}
	for _, tc := range cases {
		if got := AsError(tc.err).Kind; got != tc.kind {
			t.Errorf("AsError(%v) = %s, want %s", tc.err, got, tc.kind)
		}
	}
}

func TestRetryable(t *testing.T) {
	want := map[Kind]bool{KindRateLimited: true, KindUnavailable: true, KindTimeout: true,
		KindCanceled: false, KindRefused: false, KindTruncated: false, KindMisconfigured: false}
	for k, w := range want {
		if (&Error{Kind: k}).Retryable() != w {
			t.Errorf("%s retryable = %v", k, !w)
		}
	}
	if e := (&Error{Kind: KindRateLimited, Status: 429}); e.Error() != "llm: rate_limited (HTTP 429)" {
		t.Errorf("Error() = %q", e.Error())
	}
}

func writeScript(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "script.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestFakeScript(t *testing.T) {
	f, err := LoadScript(writeScript(t, `{"rules":[
		{"match":"unknown_column","reply":"fixed"},
		{"match":"broken","reply":"not json"},
		{"match":"outage","error":"unavailable"},
		{"match":"slow","reply":"late","delay_ms":5000},
		{"match":"","reply":"default"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	ask := func(ctx context.Context, msgs ...string) (Response, error) {
		req := Request{}
		for _, m := range msgs {
			req.Messages = append(req.Messages, Message{Role: RoleUser, Text: m})
		}
		return f.Complete(ctx, req)
	}
	if r, _ := ask(context.Background(), "broken please"); r.Text != "not json" {
		t.Errorf("reply = %q", r.Text)
	}
	// The last user message decides, so repair feedback can be scripted.
	if r, _ := ask(context.Background(), "broken please", "problems: unknown_column"); r.Text != "fixed" {
		t.Errorf("reply = %q", r.Text)
	}
	if _, err := ask(context.Background(), "outage"); AsError(err).Kind != KindUnavailable {
		t.Errorf("err = %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := ask(ctx, "slow"); AsError(err).Kind != KindTimeout {
		t.Errorf("slow err = %v", err)
	}
	if r, _ := ask(context.Background(), "anything"); r.Text != "default" {
		t.Errorf("reply = %q", r.Text)
	}
	if len(f.Calls()) != 5 || f.External() || f.Name() != FakeProviderName {
		t.Errorf("calls = %d", len(f.Calls()))
	}
}

func TestFakeWithoutMatchFailsClosed(t *testing.T) {
	f := &FakeProvider{Rules: []Rule{{Match: "only this", Reply: "x"}}}
	if _, err := f.Complete(context.Background(), Request{Messages: []Message{{Role: RoleUser, Text: "other"}}}); AsError(err).Kind != KindMisconfigured {
		t.Fatalf("err = %v", err)
	}
}

func TestLoadScriptRejectsBadFiles(t *testing.T) {
	for name, body := range map[string]string{
		"no rules":      `{"rules":[]}`,
		"unknown key":   `{"rules":[{"match":"","reply":"x","shell":"rm"}]}`,
		"unknown error": `{"rules":[{"match":"","error":"explode"}]}`,
		"bad delay":     `{"rules":[{"match":"","reply":"x","delay_ms":-1}]}`,
		"not json":      `rules`,
	} {
		if _, err := LoadScript(writeScript(t, body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := LoadScript(filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Error("missing file accepted")
	}
}
