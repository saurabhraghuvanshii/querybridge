// Package gateway builds a gateway from its configuration. The standalone
// service (cmd/querybridge) and the embedded one (pkg/querybridge) both use
// it, so that they cannot differ in what they check.
package gateway

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/adapter/builtin"
	"github.com/saurabhraghuvanshii/querybridge/internal/agent"
	"github.com/saurabhraghuvanshii/querybridge/internal/api"
	"github.com/saurabhraghuvanshii/querybridge/internal/audit"
	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/breaker"
	"github.com/saurabhraghuvanshii/querybridge/internal/buildinfo"
	"github.com/saurabhraghuvanshii/querybridge/internal/config"
	"github.com/saurabhraghuvanshii/querybridge/internal/credentials"
	"github.com/saurabhraghuvanshii/querybridge/internal/datasource"
	"github.com/saurabhraghuvanshii/querybridge/internal/embed"
	"github.com/saurabhraghuvanshii/querybridge/internal/health"
	"github.com/saurabhraghuvanshii/querybridge/internal/httpserver"
	"github.com/saurabhraghuvanshii/querybridge/internal/intent"
	"github.com/saurabhraghuvanshii/querybridge/internal/introspect"
	"github.com/saurabhraghuvanshii/querybridge/internal/limits"
	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
	"github.com/saurabhraghuvanshii/querybridge/internal/llm/claude"
	"github.com/saurabhraghuvanshii/querybridge/internal/metastore"
	"github.com/saurabhraghuvanshii/querybridge/internal/pgexec"
	"github.com/saurabhraghuvanshii/querybridge/internal/policy"
	"github.com/saurabhraghuvanshii/querybridge/internal/query"
	"github.com/saurabhraghuvanshii/querybridge/internal/retrieval"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
	"github.com/saurabhraghuvanshii/querybridge/internal/telemetry"
	"github.com/saurabhraghuvanshii/querybridge/internal/vocab"
)

const (
	// maxConcurrentIntrospections bounds gateway-side schema discovery, which
	// opens connections to customer databases.
	maxConcurrentIntrospections = 2
	// writeSlack is added to the time a model or query may take for writing
	// the response.
	writeSlack = 10 * time.Second
)

// Gateway is a configured gateway.
type Gateway struct {
	// Handler serves /healthz, /readyz and /v1/.
	Handler http.Handler
	// Summary describes the configuration as log attributes, without secrets.
	Summary []any

	closers []func()
}

// Close stops running queries and closes all database connections.
func (g *Gateway) Close() {
	for i := len(g.closers) - 1; i >= 0; i-- {
		g.closers[i]()
	}
	g.closers = nil
}

// New builds a gateway. It does not wait for the metadata store; readiness
// reports it. lookup also resolves env: credential references. extra are the
// host's own adapters.
func New(ctx context.Context, cfg config.Config, lookup config.Lookup, logger *slog.Logger, extra ...adapter.Adapter) (_ *Gateway, err error) {
	g := &Gateway{}
	logger = telemetry.Logger(logger)
	defer func() {
		if err != nil {
			g.Close()
		}
	}()
	authenticator, err := loadAuthenticator(cfg, logger)
	if err != nil {
		return nil, err
	}
	deps := api.Deps{Auth: authenticator, Logger: logger, RequirePolicy: cfg.RequirePolicy, ExecutionEnabled: cfg.Execution.Enabled}
	if cfg.Engine == config.EngineModel {
		// Room for the whole model budget plus validation and encoding.
		deps.GenerateWriteTimeout = cfg.LLM.Timeout + writeSlack
	}
	var tel *telemetry.Telemetry
	if cfg.Telemetry {
		if tel, err = telemetry.New(ctx, buildinfo.ServiceName, buildinfo.Version, logger); err != nil {
			return nil, err
		}
		g.closers = append(g.closers, tel.Close)
	}
	watch := telemetry.Sources{Pools: map[string]func() telemetry.PoolStats{}, Limits: map[string]func() (int, int){},
		Circuits: map[string]func() int{}}
	l := cfg.Limits
	deps.MetadataTimeout = cfg.MetadataTimeout
	deps.Requests, deps.GenerationRate = limits.NewRate(l.RateLimit, nil), limits.NewRate(l.GenerationRateLimit, nil)
	deps.Generations = limits.NewGate(l.GenerationConcurrency, l.GenerationTenantConcurrency)
	watch.Limits["generation"] = deps.Generations.Usage
	circuit := func(name string) *breaker.Breaker {
		b := breaker.New(name, l.BreakerFailures, l.BreakerCooldown, logger)
		if b != nil {
			watch.Circuits[name] = func() int { return int(b.State()) }
		}
		return b
	}
	retriever := retrieval.Retriever{QueryTimeout: cfg.Embed.QueryTimeout, Logger: logger}
	var discoverer adapter.SchemaDiscoverer
	var executor adapter.Executor
	var check health.Check = metastore.NotConfiguredCheck{}
	if cfg.MetadataDSN != "" {
		store, err := metastore.OpenSize(ctx, cfg.MetadataDSN, cfg.MetadataMaxConns)
		if err != nil {
			return nil, err
		}
		watch.Pools["metadata"] = store.PoolStats
		g.closers = append(g.closers, store.Close)
		check = store
		deps.Datasources = datasource.NewPGStore(store.Pool())
		deps.Schemas = schema.NewPGRegistry(store.Pool())
		deps.Vocabulary = vocab.NewPGStore(store.Pool())
		deps.Policies = policy.NewPGStore(store.Pool())
		if embedder := buildEmbedder(cfg.Embed, circuit, logger); embedder != nil {
			index := retrieval.NewPGStore(store.Pool())
			deps.Indexer = retrieval.NewIndexer(embedder, index, cfg.Embed.RefreshTimeout, logger)
			retriever.Embedder, retriever.Store = embedder, index
		}
		resolver := credentials.Resolver{Dir: cfg.CredentialsDir, LookupEnv: lookup}
		discoverer = introspect.NewGatewayDiscoverer(resolver, maxConcurrentIntrospections, cfg.IntrospectionTimeout)
		if x := cfg.Execution; x.Enabled {
			e := pgexec.New(resolver, pgexec.Config{Timeout: x.Timeout, StatementTimeout: x.StatementTimeout, LockTimeout: x.LockTimeout,
				MaxConcurrent: x.Concurrency, MaxPerTenant: x.TenantConcurrency, MaxPools: x.MaxPools,
				MaxRows: x.MaxRows, MaxBytes: x.MaxBytes, RequireRLS: x.RequireRLS}, logger)
			g.closers = append(g.closers, e.Close)
			watch.Pools["execution"], watch.Limits["execution"] = e.PoolStats, e.Usage
			executor, deps.Audit = e, audit.NewPGLog(store.Pool())
			deps.ExecuteWriteTimeout = x.Timeout + writeSlack
		}
	} else {
		logger.Warn("metadata store not configured; /readyz will report not_ready and datasource APIs return 503",
			"env", config.EnvMetadataDSN)
	}

	if deps.Adapters, err = builtin.New(discoverer, executor, extra...); err != nil {
		return nil, err
	}
	provider, err := buildProvider(cfg, circuit, logger)
	if err != nil {
		return nil, err
	}
	if cfg.Agent.Enabled {
		provider = llm.Metered(provider) // also counts what the engine uses for it
		deps.Agent = buildAgent(cfg, provider, retriever, logger)
		deps.AnalysisWriteTimeout = cfg.Agent.Timeout + writeSlack
	}
	if deps.Engine, err = buildEngine(cfg, provider, retriever, logger); err != nil {
		return nil, err
	}
	hh := health.NewHandler(buildinfo.ServiceName, buildinfo.Version, cfg.ReadinessTimeout, logger, check)
	if err = tel.Observe(watch); err != nil {
		return nil, err
	}
	g.Handler = httpserver.NewHandler(hh, tel.Middleware(api.NewHandler(deps)), logger)
	g.Summary = []any{
		"metadata_store", config.RedactDSN(cfg.MetadataDSN),
		"readiness_checks", hh.CheckNames(),
		"engine", deps.Engine.Name(),
		"adapters", deps.Adapters.Kinds(),
		"api_keys", authenticator.KeyCount(),
		"policy_required", cfg.RequirePolicy,
		"execution_enabled", cfg.Execution.Enabled,
		"analysis_enabled", cfg.Agent.Enabled,
		"telemetry", tel != nil,
	}
	return g, nil
}

// Migrate applies pending migrations of the metadata store and returns
// their versions. It is safe to run concurrently and repeatedly.
func Migrate(ctx context.Context, cfg config.Config) ([]int, error) {
	if cfg.MetadataDSN == "" {
		return nil, fmt.Errorf("migrate: %s is required", config.EnvMetadataDSN)
	}
	store, err := metastore.Open(ctx, cfg.MetadataDSN)
	if err != nil {
		return nil, err
	}
	defer store.Close()
	return store.Migrate(ctx)
}

// loadAuthenticator loads the API key file. A missing setting yields an
// empty key set (every /v1 request is rejected); an invalid file aborts
// startup.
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

// buildProvider returns the model engine's provider behind its circuit, nil
// for other engines. The agent uses the same one.
// External providers were approved by QB_LLM_ALLOW_EXTERNAL (enforced by
// config.Load).
func buildProvider(cfg config.Config, circuit func(string) *breaker.Breaker, logger *slog.Logger) (llm.Provider, error) {
	if cfg.Engine != config.EngineModel {
		return nil, nil
	}
	switch cfg.LLM.Provider {
	case config.LLMProviderAnthropic:
		p := claude.New(claude.Config{Model: cfg.LLM.Model, MaxTokens: cfg.LLM.MaxTokens, Effort: cfg.LLM.Effort,
			BaseURL: cfg.LLM.BaseURL})
		logger.Warn("model engine sends each datasource's effective schema and end-user questions to an external provider",
			"provider", p.Name(), "model", p.Model(), "env", config.EnvLLMAllowExternal)
		return breaker.Provider(p, circuit("model")), nil
	case config.LLMProviderFake:
		p, err := llm.LoadScript(cfg.LLM.FakeScript)
		if err != nil {
			return nil, err
		}
		logger.Warn("FAKE model provider enabled: answers are scripted and must not be used as real query plans",
			"env", config.EnvLLMProvider)
		return breaker.Provider(p, circuit("model")), nil
	}
	return nil, fmt.Errorf("unknown model provider %q", cfg.LLM.Provider)
}

// buildAgent returns the agent. It shows rows to the model only if they stay
// on this host or the operator approved sending them. The embedding server
// counts too: it gets the questions the model writes after reading rows.
func buildAgent(cfg config.Config, p llm.Provider, retriever retrieval.Retriever, logger *slog.Logger) *agent.Agent {
	c := cfg.Agent
	external := p.External() || cfg.Embed.External
	if external && c.SendRows {
		logger.Warn("analysis sends rows of query results to an external provider", "provider", p.Name(), "env", config.EnvAgentSendRows)
	}
	return agent.New(agent.Config{Provider: p, MaxTokens: cfg.LLM.MaxTokens, AttemptTimeout: cfg.LLM.AttemptTimeout,
		Max: agent.Limits{Steps: c.MaxSteps, ToolCalls: c.MaxToolCalls, Queries: c.MaxQueries, Rows: c.MaxRows,
			Tokens: c.MaxTokens, TimeoutMS: int(c.Timeout.Milliseconds())},
		ShowRows: !external || c.SendRows, Retriever: retriever, Logger: logger})
}

// buildEngine returns the configured query engine; p is for the model engine.
func buildEngine(cfg config.Config, p llm.Provider, retriever retrieval.Retriever, logger *slog.Logger) (query.Engine, error) {
	switch cfg.Engine {
	case config.EngineModel:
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
func buildEmbedder(c config.EmbedConfig, circuit func(string) *breaker.Breaker, logger *slog.Logger) embed.Embedder {
	switch c.Provider {
	case config.EmbedProviderLocal:
		return embed.Local{}
	case config.EmbedProviderOpenAI:
		if c.External {
			logger.Warn("search index sends schema metadata, vocabulary and end-user questions to an external embedding server",
				"model", c.Model, "env", config.EnvEmbedAllowExternal)
		}
		return breaker.Embedder(embed.NewOpenAI(embed.OpenAIConfig{BaseURL: c.BaseURL, Model: c.Model, Dimensions: c.Dimensions,
			APIKey: c.APIKey, External: c.External}), circuit("embedder"))
	}
	return nil
}
