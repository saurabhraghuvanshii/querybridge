// Command embedded is a host application with a QueryBridge gateway inside.
//
// It has its own login (here a fixed list of demo tokens) and mounts the
// gateway at /querybridge/. Browsers only ever see the host's token: the API
// key and the principal headers are added on the server.
//
//	make up   # metadata store and an API key
//	QB_API_KEYS_FILE=$PWD/.local/api-keys.json QB_API_KEY=$(cat .local/dev-api-key) \
//	  QB_METADATA_DATABASE_URL='postgres://qb_meta:qb_dev_only_meta@127.0.0.1:55432/querybridge_meta?sslmode=disable' \
//	  go run ./examples/embedded
//	curl -H 'Authorization: Bearer demo-alice' http://127.0.0.1:8090/querybridge/v1/whoami
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/pkg/querybridge"
)

// user is what the host knows about whoever is logged in.
type user struct {
	tenant, id string
	roles      []string
}

// sessions stands in for the host's real login.
var sessions = map[string]user{
	"demo-alice": {"alpha_outfitters", "alice", []string{"analyst"}},
	"demo-bob":   {"beta_books", "bob", nil},
}

// asCurrentUser authenticates the request like the rest of the host and
// passes it on as that user. It removes every identity header of the client
// first; otherwise a browser could choose its own tenant or roles.
func asCurrentUser(apiKey string, gateway http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		u, ok := sessions[token]
		if !ok {
			http.Error(w, "not logged in", http.StatusUnauthorized)
			return
		}
		r = r.Clone(r.Context())
		for h := range r.Header {
			if strings.HasPrefix(h, "Qb-") {
				r.Header.Del(h)
			}
		}
		r.Header.Set("Authorization", "Bearer "+apiKey)
		r.Header.Set("QB-Tenant", u.tenant)
		r.Header.Set("QB-Subject", u.id)
		if len(u.roles) > 0 {
			r.Header.Set("QB-Roles", strings.Join(u.roles, ","))
		}
		gateway.ServeHTTP(w, r)
	})
}

// newHandler is the host's router.
func newHandler(apiKey string, gateway http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("the host application\n"))
	})
	mux.Handle("/querybridge/v1/", http.StripPrefix("/querybridge", asCurrentUser(apiKey, gateway)))
	return mux
}

func run(ctx context.Context) error {
	apiKey := os.Getenv("QB_API_KEY")
	if apiKey == "" {
		return errors.New("QB_API_KEY is required")
	}
	if _, err := querybridge.Migrate(ctx, querybridge.Options{}); err != nil {
		return err
	}
	gw, err := querybridge.New(ctx, querybridge.Options{})
	if err != nil {
		return err
	}
	defer gw.Close()

	addr := os.Getenv("ADDR")
	if addr == "" {
		addr = "127.0.0.1:8090"
	}
	srv := &http.Server{Addr: addr, Handler: newHandler(apiKey, gw.Handler()),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 30 * time.Second}
	context.AfterFunc(ctx, func() {
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(c)
	})
	log.Printf("host application on http://%s, gateway at /querybridge/v1/", addr)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx); err != nil {
		log.Fatal(err)
	}
}
