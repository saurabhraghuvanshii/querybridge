package apierror

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// TestInternalErrors: the caller learns whether trying again helps, and
// nothing else; the log has the rest, without data.
func TestInternalErrors(t *testing.T) {
	_, refused := pgconn.Connect(context.Background(), "postgres://u:secret@127.0.0.1:1/db?connect_timeout=1")
	pg := func(code string) error { return &pgconn.PgError{Code: code, Message: "secret"} }
	for _, tc := range []struct {
		name   string
		err    error
		status int
		retry  string
	}{
		{"bug", errors.New("nil map"), 500, ""},
		{"constraint", pg("23505"), 500, ""},
		{"bad statement", pg("42601"), 500, ""},
		{"deadline", context.DeadlineExceeded, 503, "1"},
		{"refused", refused, 503, "1"},
		{"connection lost", io.ErrUnexpectedEOF, 503, "1"},
		{"too many connections", pg("53300"), 503, "1"},
		{"shutting down", pg("57P01"), 503, "1"},
		{"canceled", context.Canceled, 503, ""},
	} {
		var log strings.Builder
		w := httptest.NewRecorder()
		Write(w, httptest.NewRequest(http.MethodGet, "/v1/secret", nil), slog.New(slog.NewTextHandler(&log, nil)), fmt.Errorf("store: %w", tc.err))
		if w.Code != tc.status || w.Header().Get("Retry-After") != tc.retry {
			t.Errorf("%s: %d, Retry-After %q", tc.name, w.Code, w.Header().Get("Retry-After"))
		}
		if !strings.Contains(log.String(), "store: ") || strings.Contains(log.String()+w.Body.String(), "secret") {
			t.Errorf("%s: logged %s, answered %s", tc.name, log.String(), w.Body)
		}
	}
}

func TestRetryAfterIsRoundedUp(t *testing.T) {
	base := New(429, CodeRateLimited, "m")
	w := httptest.NewRecorder()
	Write(w, httptest.NewRequest(http.MethodGet, "/", nil), nil, base.Later(1100*time.Millisecond))
	if got := w.Header().Get("Retry-After"); got != "2" || base.RetryAfter != 0 {
		t.Errorf("%q, %v", got, base.RetryAfter)
	}
}
