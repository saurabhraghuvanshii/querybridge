// Command querybridge runs the QueryBridge gateway.
//
// Usage:
//
//	querybridge [serve]         # serve HTTP (configured via QB_* env vars)
//	querybridge -healthcheck    # probe the local /healthz endpoint; exit 0 if healthy
//	querybridge -version        # print version and exit
//	querybridge migrate         # apply metadata store migrations
//	querybridge keygen ...      # create an API key (see keygen -h)
//	querybridge introspect ...  # introspect a PostgreSQL schema; print or upload the snapshot
//	querybridge ir validate ... # validate a qb.ir/v1 document offline against a snapshot
//	querybridge pg check-role .. # check that a PostgreSQL role is read-only and tenant-restricted
//	querybridge pg rls ...      # print row-level security policies for a snapshot
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/adapter/builtin"
	"github.com/saurabhraghuvanshii/querybridge/internal/api"
	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/buildinfo"
	"github.com/saurabhraghuvanshii/querybridge/internal/config"
	"github.com/saurabhraghuvanshii/querybridge/internal/credentials"
	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
	"github.com/saurabhraghuvanshii/querybridge/internal/embed"
	"github.com/saurabhraghuvanshii/querybridge/internal/health"
	"github.com/saurabhraghuvanshii/querybridge/internal/httpserver"
	"github.com/saurabhraghuvanshii/querybridge/internal/intent"
	"github.com/saurabhraghuvanshii/querybridge/internal/introspect"
	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
	"github.com/saurabhraghuvanshii/querybridge/internal/llm/claude"
	"github.com/saurabhraghuvanshii/querybridge/internal/metastore"
	"github.com/saurabhraghuvanshii/querybridge/internal/policy"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
	"github.com/saurabhraghuvanshii/querybridge/internal/retrieval"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
	"github.com/saurabhraghuvanshii/querybridge/internal/vocab"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.LookupEnv, os.Stdout, os.Stderr, nil); err != nil {
		fmt.Fprintln(os.Stderr, "querybridge:", err)
		os.Exit(1)
	}
}

// run is the testable entry point. If ready is non-nil, the bound listener
// address is sent on it once the server is accepting connections.
func run(ctx context.Context, args []string, lookup config.Lookup, stdout, stderr io.Writer, ready chan<- string) error {
	if len(args) > 0 {
		switch args[0] {
		case "serve":
			args = args[1:]
		case "migrate":
			return runMigrate(ctx, args[1:], lookup, stdout, stderr)
		case "keygen":
			return runKeygen(args[1:], stdout, stderr)
		case "introspect":
			return runIntrospect(ctx, args[1:], lookup, stdout, stderr)
		case "ir":
			return runIR(args[1:], os.Stdin, stdout, stderr)
		case "pg":
			return runPG(ctx, args[1:], lookup, stdout, stderr)
		case "adapters":
			return runAdapters(args[1:], stdout, stderr)
		}
	}
	fs := flag.NewFlagSet("querybridge", flag.ContinueOnError)
	fs.SetOutput(stderr)
	showVersion := fs.Bool("version", false, "print version and exit")
	healthcheck := fs.Bool("healthcheck", false, "probe the local /healthz endpoint and exit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *showVersion {
		_, err := fmt.Fprintf(stdout, "%s %s (%s)\n", buildinfo.ServiceName, buildinfo.Version, buildinfo.Commit)
		return err
	}

	cfg, err := config.Load(lookup)
	if err != nil {
		return err
	}
	if *healthcheck {
		return probe(ctx, cfg.HTTPAddr)
	}

	logger := newLogger(stdout, cfg.LogLevel)

	authenticator, err := loadAuthenticator(cfg, logger)
	if err != nil {
		return err
	}
	deps := api.Deps{Auth: authenticator, Logger: logger, RequirePolicy: cfg.RequirePolicy}
	if cfg.Engine == config.EngineModel {
		// Room for the whole model budget plus validation and encoding.
		deps.GenerateWriteTimeout = cfg.LLM.Timeout + generateWriteSlack
	}
	retriever := retrieval.Retriever{QueryTimeout: cfg.Embed.QueryTimeout, Logger: logger}
	var discoverer adapter.SchemaDiscoverer
	var check health.Check = metastore.NotConfiguredCheck{}
	if cfg.MetadataDSN != "" {
		store, err := metastore.Open(ctx, cfg.MetadataDSN)
		if err != nil {
			return err
		}
		defer store.Close()
		check = store
		deps.Datasources = datasource.NewPGStore(store.Pool())
		deps.Schemas = schema.NewPGRegistry(store.Pool())
		deps.Vocabulary = vocab.NewPGStore(store.Pool())
		deps.Policies = policy.NewPGStore(store.Pool())
		if embedder := buildEmbedder(cfg.Embed, logger); embedder != nil {
			index := retrieval.NewPGStore(store.Pool())
			deps.Indexer = retrieval.NewIndexer(embedder, index, cfg.Embed.RefreshTimeout, logger)
			retriever.Embedder, retriever.Store = embedder, index
		}
		discoverer = introspect.NewGatewayDiscoverer(
			credentials.Resolver{Dir: cfg.CredentialsDir}, maxConcurrentIntrospections, cfg.IntrospectionTimeout)
	} else {
		logger.Warn("metadata store not configured; /readyz will report not_ready and datasource APIs return 503",
			"env", config.EnvMetadataDSN)
	}

	if deps.Adapters, err = builtin.New(discoverer); err != nil {
		return err
	}
	engine, err := buildEngine(cfg, retriever, logger)
	if err != nil {
		return err
	}
	deps.Engine = engine

	hh := health.NewHandler(buildinfo.ServiceName, buildinfo.Version, cfg.ReadinessTimeout, logger, check)
	srv := httpserver.NewServer(cfg.HTTPAddr, httpserver.NewHandler(hh, api.NewHandler(deps), logger),
		cfg.ReadHeaderTimeout, logger)

	ln, err := net.Listen("tcp", cfg.HTTPAddr)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	logger.Info("gateway starting",
		"addr", ln.Addr().String(),
		"version", buildinfo.Version,
		"metadata_store", config.RedactDSN(cfg.MetadataDSN),
		"readiness_checks", hh.CheckNames(),
		"engine", engine.Name(),
		"adapters", deps.Adapters.Kinds(),
		"api_keys", authenticator.KeyCount(),
		"policy_required", cfg.RequirePolicy,
		"execution_enabled", false)

	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()
	if ready != nil {
		ready <- ln.Addr().String()
	}

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
	}

	logger.Info("gateway shutting down", "timeout", cfg.ShutdownTimeout.String())
	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	if err := <-errCh; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	logger.Info("gateway stopped")
	return nil
}

func newLogger(w io.Writer, level string) *slog.Logger {
	var l slog.Level
	_ = l.UnmarshalText([]byte(level)) // validated by config.Load
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: l}))
}

// probe is used as the container HEALTHCHECK (the runtime image has no shell
// or curl). Wildcard listen addresses are probed via loopback.
func probe(ctx context.Context, addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(host, port)+"/healthz", nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("healthcheck: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthcheck: status %d", resp.StatusCode)
	}
	return nil
}

// loadAuthenticator loads the API key file. A missing setting yields an
// empty key set (every /v1 request is rejected); an invalid file aborts
// startup.
// maxConcurrentIntrospections bounds gateway-side schema discovery, which
// opens connections to customer databases.
const maxConcurrentIntrospections = 2

func loadAuthenticator(cfg config.Config, logger *slog.Logger) (*auth.Authenticator, error) {
	if cfg.APIKeysFile == "" {
		logger.Warn("no API key file configured; every /v1 request will be rejected", "env", config.EnvAPIKeysFile)
		return auth.NewAuthenticator(auth.KeyFile{Version: auth.KeyFileVersion}, nil), nil
	}
	kf, err := auth.LoadKeyFile(cfg.APIKeysFile)
	if err != nil {
		return nil, err
	}
	return auth.NewAuthenticator(kf, nil), nil
}

// generateWriteSlack is added to QB_LLM_TIMEOUT for generate responses.
const generateWriteSlack = 10 * time.Second

// buildEngine returns the configured query engine. The model engine needs a
// provider; external providers were approved by QB_LLM_ALLOW_EXTERNAL
// (enforced by config.Load).
func buildEngine(cfg config.Config, retriever retrieval.Retriever, logger *slog.Logger) (query.Engine, error) {
	switch cfg.Engine {
	case config.EngineModel:
		var p llm.Provider
		switch cfg.LLM.Provider {
		case config.LLMProviderAnthropic:
			p = claude.New(claude.Config{Model: cfg.LLM.Model, MaxTokens: cfg.LLM.MaxTokens, Effort: cfg.LLM.Effort,
				BaseURL: cfg.LLM.BaseURL})
			logger.Warn("model engine sends each datasource's effective schema and end-user questions to an external provider",
				"provider", p.Name(), "model", p.Model(), "env", config.EnvLLMAllowExternal)
		case config.LLMProviderFake:
			f, err := llm.LoadScript(cfg.LLM.FakeScript)
			if err != nil {
				return nil, err
			}
			p = f
			logger.Warn("FAKE model provider enabled: answers are scripted and must not be used as real query plans",
				"env", config.EnvLLMProvider)
		default:
			return nil, fmt.Errorf("unknown model provider %q", cfg.LLM.Provider)
		}
		c := intent.DefaultConfig()
		c.Timeout, c.AttemptTimeout = cfg.LLM.Timeout, cfg.LLM.AttemptTimeout
		c.MaxRepairs, c.MaxRetries = cfg.LLM.MaxRepairs, cfg.LLM.MaxRetries
		c.MaxPromptBytes, c.MaxTokens = cfg.LLM.MaxPromptBytes, cfg.LLM.MaxTokens
		c.Retrieval = intent.RetrievalConfig{Mode: intent.RetrievalMode(cfg.LLM.Retrieval),
			FullSchemaBytes: cfg.LLM.RetrievalFullSchemaBytes, MaxResources: cfg.LLM.RetrievalMaxResources, Retriever: retriever}
		c.Logger = logger
		return intent.New(p, c), nil
	case config.EngineFake:
		logger.Warn("FAKE query engine enabled: responses are simulated and must not be used as real query plans",
			"env", config.EnvEngine)
	}
	return query.NewEngine(cfg.Engine)
}

// buildEmbedder returns the configured embedder, nil for none. Servers
// beyond this host were approved by QB_EMBED_ALLOW_EXTERNAL (enforced by
// config.Load).
func buildEmbedder(c config.EmbedConfig, logger *slog.Logger) embed.Embedder {
	switch c.Provider {
	case config.EmbedProviderLocal:
		return embed.Local{}
	case config.EmbedProviderOpenAI:
		if c.External {
			logger.Warn("search index sends schema metadata, vocabulary and end-user questions to an external embedding server",
				"model", c.Model, "env", config.EnvEmbedAllowExternal)
		}
		return embed.NewOpenAI(embed.OpenAIConfig{BaseURL: c.BaseURL, Model: c.Model, Dimensions: c.Dimensions,
			APIKey: c.APIKey, External: c.External})
	}
	return nil
}
