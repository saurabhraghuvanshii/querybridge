package telemetry

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel/trace"
)

// private are fields that must not be logged: they say who did something, or
// are text of the caller. Tenants are found through datasource_id, which
// belongs to one tenant, and people through the audit trail and request_id.
var private = []string{"tenant", "tenant_id", "subject", "roles", "question", "value", "values", "query", "sql", "path", "dsn"}

// logHandler adds the request's IDs and leaves private fields out.
type logHandler struct {
	next slog.Handler
	// hasID: request_id was added with Logger.With.
	hasID bool
}

// Logger returns l with request_id, trace_id and span_id on every line that
// is logged with a request's context, and without private fields. It is the
// backstop for call sites, not a licence to pass them.
func Logger(l *slog.Logger) *slog.Logger {
	if _, ok := l.Handler().(logHandler); ok {
		return l
	}
	return slog.New(logHandler{next: l.Handler()})
}

func (h logHandler) Enabled(ctx context.Context, l slog.Level) bool { return h.next.Enabled(ctx, l) }

func (h logHandler) Handle(ctx context.Context, rec slog.Record) error {
	out := slog.NewRecord(rec.Time, rec.Level, rec.Message, rec.PC)
	hasID := h.hasID
	rec.Attrs(func(a slog.Attr) bool {
		if !isPrivate(a) {
			hasID = hasID || a.Key == "request_id"
			out.AddAttrs(a)
		}
		return true
	})
	r := requestFrom(ctx)
	if r != nil && r.id != "" && !hasID {
		out.AddAttrs(slog.String("request_id", r.id))
	}
	sc := trace.SpanContextFromContext(ctx)
	if r != nil && (!sc.IsValid() || sc.IsRemote()) {
		sc = r.span // outside of the middleware, as the access log is
	}
	if sc.IsValid() {
		out.AddAttrs(slog.String("trace_id", sc.TraceID().String()), slog.String("span_id", sc.SpanID().String()))
	}
	return h.next.Handle(ctx, out)
}

func (h logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	attrs = slices.DeleteFunc(slices.Clone(attrs), isPrivate)
	h.hasID = h.hasID || slices.ContainsFunc(attrs, func(a slog.Attr) bool { return a.Key == "request_id" })
	h.next = h.next.WithAttrs(attrs)
	return h
}

func (h logHandler) WithGroup(name string) slog.Handler {
	h.next = h.next.WithGroup(name)
	return h
}

func isPrivate(a slog.Attr) bool { return slices.Contains(private, a.Key) }

// ErrText returns err's message for a log. Messages of PostgreSQL can quote
// values, and those about connections contain host and user; those of HTTP
// clients start with the URL.
func ErrText(err error) string {
	if err == nil {
		return ""
	}
	text := err.Error()
	var pe *pgconn.PgError
	var ce *pgconn.ConnectError
	var parse *pgconn.ParseConfigError
	var ue *url.Error
	if errors.As(err, &ue) {
		text = strings.ReplaceAll(text, ue.Error(), "request failed: "+ErrText(ue.Err))
	}
	// A failed login is a PgError inside a ConnectError.
	if errors.As(err, &ce) {
		text = strings.ReplaceAll(text, ce.Error(), "cannot connect to the database")
	}
	if errors.As(err, &parse) {
		text = strings.ReplaceAll(text, parse.Error(), "invalid connection string")
	}
	if errors.As(err, &pe) {
		return strings.ReplaceAll(text, pe.Error(), "database error") + " (SQLSTATE " + pe.Code + ")"
	}
	return text
}
