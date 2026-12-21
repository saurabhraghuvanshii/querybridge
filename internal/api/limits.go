package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/apierror"
	"github.com/saurabhraghuvanshii/querybridge/internal/httpserver"
	"github.com/saurabhraghuvanshii/querybridge/internal/limits"
	"github.com/saurabhraghuvanshii/querybridge/internal/telemetry"
)

// busyRetryAfter is a guess: nobody knows when a slot becomes free.
const busyRetryAfter = time.Second

// ownDeadline are the routes that do more than use the metadata store. They
// bound that work themselves and call metadata for the rest.
var ownDeadline = map[string]bool{
	"/v1/queries/generate":                      true,
	"/v1/queries/execute":                       true,
	"/v1/analyses":                              true,
	"/v1/datasources/{id}/schema/discover":      true,
	"/v1/datasources/{id}/search-index/refresh": true,
}

// metadata bounds a use of the metadata store. Without it, requests would
// pile up behind a store that hangs or has no connection left.
func (s *server) metadata(ctx context.Context) (context.Context, context.CancelFunc) {
	d := s.MetadataTimeout
	if d <= 0 {
		d = DefaultMetadataTimeout
	}
	return context.WithTimeout(ctx, d)
}

func (s *server) bounded(pattern string, next http.HandlerFunc) http.HandlerFunc {
	if ownDeadline[pattern] {
		return next
	}
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := s.metadata(r.Context())
		if r.ContentLength != 0 { // the body may take as long as the server allows
			cancel()
			ctx, cancel = context.WithTimeout(r.Context(), httpserver.ReadTimeout)
		}
		defer cancel()
		next(w, r.WithContext(ctx))
	}
}

// rateLimited counts every authenticated request against its tenant.
func (s *server) rateLimited(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ok, wait := s.Requests.Allow(principal(r).Tenant); !ok {
			telemetry.Refused(r.Context(), "requests", "rate")
			s.fail(w, r, apierror.New(http.StatusTooManyRequests, apierror.CodeRateLimited,
				"the tenant has made too many requests; try again later").Later(wait))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// enterGeneration takes one of the tenant's slots for a generation, or
// refuses at once. leave must be called when it is over.
func (s *server) enterGeneration(r *http.Request) (leave func(), err error) {
	tenant := principal(r).Tenant
	leave, err = s.Generations.Enter(tenant)
	switch {
	case errors.Is(err, limits.ErrTenantFull):
		telemetry.Refused(r.Context(), "generation", "tenant")
		return nil, apierror.New(http.StatusTooManyRequests, apierror.CodeRateLimited,
			"too many of the tenant's questions are being answered; try again later").Later(busyRetryAfter)
	case err != nil:
		telemetry.Refused(r.Context(), "generation", "total")
		return nil, apierror.New(http.StatusServiceUnavailable, apierror.CodeGenerationBusy,
			"too many questions are being answered; try again later").Later(busyRetryAfter)
	}
	// Last, so that a request that found no slot does not use up the budget.
	if ok, wait := s.GenerationRate.Allow(tenant); !ok {
		leave()
		telemetry.Refused(r.Context(), "generation", "rate")
		return nil, apierror.New(http.StatusTooManyRequests, apierror.CodeRateLimited,
			"the tenant has asked too many questions; try again later").Later(wait)
	}
	return leave, nil
}
