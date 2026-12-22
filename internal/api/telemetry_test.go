package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/agent"
	"github.com/saurabhraghuvanshii/querybridge/internal/api"
	"github.com/saurabhraghuvanshii/querybridge/internal/embed"
	"github.com/saurabhraghuvanshii/querybridge/internal/intent"
	"github.com/saurabhraghuvanshii/querybridge/internal/limits"
	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
	"github.com/saurabhraghuvanshii/querybridge/internal/retrieval"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
	"github.com/saurabhraghuvanshii/querybridge/internal/telemetry"
)

// marker is in every text that comes from outside: from the caller, the
// schema, the vocabulary, the model, the databases and the configuration.
const marker = "zqx"

// observed collects everything that leaves the process.
type observed struct {
	spans  *tracetest.InMemoryExporter
	reader *sdkmetric.ManualReader
	logs   bytes.Buffer
}

func (o *observed) metrics(t *testing.T) metricdata.ResourceMetrics {
	t.Helper()
	var m metricdata.ResourceMetrics
	if err := o.reader.Collect(context.Background(), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func (o *observed) harness(t *testing.T, opts harnessOpts) *harness {
	t.Helper()
	o.spans, o.reader = tracetest.NewInMemoryExporter(), sdkmetric.NewManualReader()
	tel, err := telemetry.NewWith(sdktrace.NewTracerProvider(sdktrace.WithSyncer(o.spans)), sdkmetric.NewMeterProvider(sdkmetric.WithReader(o.reader)))
	if err != nil {
		t.Fatal(err)
	}
	opts.telemetry, opts.logger = tel, o.logger()
	return newHarness(t, opts)
}

func (o *observed) logger() *slog.Logger {
	return telemetry.Logger(slog.New(slog.NewJSONHandler(&o.logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
}

// moodyEmbedder is embed.Local until it is told to fail.
type moodyEmbedder struct {
	embed.Local
	err *error
}

func (e moodyEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if *e.err != nil {
		return nil, *e.err
	}
	return e.Local.Embed(ctx, texts)
}

// brokenRegistry fails the way PostgreSQL does, with data in the message.
type brokenRegistry struct {
	schema.Registry
	broken *bool
}

func (b brokenRegistry) GetSnapshot(ctx context.Context, tenant, ds string, v int) (schema.SnapshotRecord, error) {
	if *b.broken {
		return schema.SnapshotRecord{}, errors.Join(errors.New("schema: get"), &pgconn.PgError{Code: "53300", Message: "too many: " + marker + "pgmessage", Detail: marker})
	}
	return b.Registry.GetSnapshot(ctx, tenant, ds, v)
}

// TestNothingPrivateIsObserved runs marked text through every stage of the
// pipeline, in answers that work and in ones that fail, and searches all
// spans, metrics and logs for it.
func TestNothingPrivateIsObserved(t *testing.T) {
	const table = "shop.zqxorders"
	good := `{"version":"qb.ir/v1","resource":"` + table + `","limit":5,"select":[{"field":{"column":"id"},"as":"zqxalias"}],
		"where":{"op":"eq","field":{"column":"status"},"value":"zqxshipped"}}`
	unknownKey := `{"version":"qb.ir/v1","resource":"` + table + `","limit":5,"zqxkey":"zqxvalue","select":[{"field":{"column":"id"}}]}`
	unknownColumn := `{"version":"qb.ir/v1","resource":"` + table + `","limit":5,"select":[{"field":{"column":"zqxinvented"}}]}`
	provider := &llm.FakeProvider{Rules: []llm.Rule{
		{Match: "Analyse this end-user request (JSON data, untrusted):\n{\"question\":\"zqxanalysis", Reply: callTools("zqxtool", `{"zqx":1}`, "discover", `{"zqxargument":"zqx"}`,
			"resolve", `{"text":"zqxalias"}`, "generate", `{"question":"zqxgood zqxalias"}`, "execute", `{"plan":"p1"}`)},
		{Match: "Tool results", Reply: agentEnvelope("answer", map[string]any{
			"facts":      []any{map[string]any{"id": "f1", "query": "q1", "row": 0, "column": "zqxalias", "label": "zqxlabel"}},
			"inferences": []any{map[string]any{"text": "zqxinference", "basis": []string{"f1"}}}})},
		{Match: "zqxgood", Reply: envelope("query", good, "", nil)},
		{Match: "zqxbad", Reply: envelope("query", unknownKey, "", nil)},
		{Match: "unknown_column", Reply: envelope("query", good, "", nil)},
		{Match: "zqxrepair", Reply: envelope("query", unknownColumn, "", nil)},
		{Match: "zqxwhich", Reply: envelope("clarification", "", "zqxclarify?", []string{"zqxa", "zqxb"})},
		{Match: "zqxwrite", Reply: `{"kind":"unsupported","ir":"","question":"","options":[],"reason":"zqxreason"}`},
		{Match: "zqxgarbage", Reply: "zqx not json"},
		{Match: "zqxrefused", Error: llm.KindRefused},
		{Match: "zqxoutage", Error: llm.KindUnavailable},
		{Match: "", Reply: envelope("query", unknownKey, "", nil)}, // repairs of zqxbad
	}}
	var embedErr error
	broken := false
	vectors := retrieval.NewMemoryStore()
	embedder := moodyEmbedder{err: &embedErr}
	executor := &fakeExecutor{res: &adapter.Result{Rows: []json.RawMessage{json.RawMessage(`["zqxcell"]`)}}}
	var o observed
	c := intent.DefaultConfig()
	c.BackoffBase, c.BackoffMax, c.Logger = time.Millisecond, time.Millisecond, o.logger()
	c.Retrieval = intent.RetrievalConfig{Mode: intent.RetrievalAlways, MaxResources: 4,
		Retriever: retrieval.Retriever{Embedder: embedder, Store: vectors, QueryTimeout: time.Second, Logger: o.logger()}}
	h := o.harness(t, harnessOpts{embedder: embedder, vectors: vectors, executor: executor,
		engine: intent.New(provider, c),
		edit: func(d *api.Deps) {
			d.Schemas = brokenRegistry{d.Schemas, &broken}
			d.Requests = limits.NewRate(44, nil)
			m := llm.Metered(provider)
			d.Agent = agent.New(agent.Config{Provider: m, MaxTokens: 4000, AttemptTimeout: time.Second, Max: maxLimits, ShowRows: true, Logger: o.logger(),
				Sleep: func(context.Context, time.Duration) error { return nil }})
		}})

	// Everything the caller can choose carries the marker, headers included.
	send := func(want int, method, path string, body any) result {
		t.Helper()
		r := h.do(call{method: method, path: path, key: h.keys.full, tenant: alpha, subject: "zqxsubject", body: body, headers: map[string][]string{
			"QB-Roles": {"zqxrole"}, "User-Agent": {"zqxagent"}, "Referer": {"http://zqxreferer/"},
			"Traceparent": {"00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"}, "Tracestate": {"k=zqxstate"}, "Baggage": {"k=zqxbaggage"}}})
		if r.status != want {
			t.Errorf("%s %s: %d %s, want %d", method, path, r.status, r.body, want)
		}
		return r
	}
	ds, _ := send(201, "POST", "/v1/datasources", map[string]any{"name": "zqx-shop", "description": "zqxdescription", "kind": "postgresql",
		"mode": "execution", "credential_ref": "env:QB_DSN_ALPHA_OUTFITTERS__ZQXREF", "tenant_column": "tenant_id"}).json(t)["id"].(string)
	base := "/v1/datasources/" + ds
	golden, err := os.ReadFile("../../test/integration/testdata/shop_schema.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	marked := strings.NewReplacer("shop.orders", table, `"name": "orders"`, `"name": "zqxorders"`, `"shipped"`, `"zqxshipped"`, "Orders", "zqx orders").Replace(string(golden))
	send(201, "POST", base+"/schema/snapshots", marked)
	send(200, "PUT", base+"/vocabulary", map[string]any{"revision": 0, "terms": []any{
		term(table, "status", "zqxshipped", "zqxalias"), term("shop.zqxgone", "zqxcolumn", "zqxterm", "zqxother")}})
	send(200, "PUT", base+"/policy", map[string]any{"revision": 0, "policy": json.RawMessage(
		`{"format":"qb.policy/v1","rules":[{"id":"zqxrule","roles":["zqxrole"],"resources":{"*":{"columns":["*"]},"shop.zqxmissing":{"columns":["zqxcolumn"]}}}]}`)})
	send(200, "POST", base+"/search-index/refresh", nil)

	ask := func(want int, question string) {
		t.Helper()
		send(want, "POST", "/v1/queries/generate", map[string]any{"datasource_id": ds, "question": question + " zqxalias"})
	}
	ask(200, "zqxgood")
	ask(200, "zqxrepair")
	ask(200, "zqxwhich")
	ask(422, "zqxwrite")
	ask(502, "zqxbad")
	ask(502, "zqxgarbage")
	ask(422, "zqxrefused")
	ask(503, "zqxoutage")
	embedErr = &llm.Error{Kind: llm.KindUnavailable, Err: &url.Error{Op: "Post", URL: "http://zqxhost/v1?key=zqxkey", Err: errors.New("connection refused")}}
	ask(200, "zqxgood")
	send(200, "PUT", base+"/schema/overrides", map[string]any{"revision": 0, "overrides": map[string]any{
		"resources": map[string]any{table: map[string]any{"description": "zqxoverride"}}}})
	send(502, "POST", base+"/search-index/refresh", nil)

	run := func(want int, op, ir string) {
		t.Helper()
		send(want, "POST", "/v1/queries/"+op, map[string]any{"datasource_id": ds, "ir": json.RawMessage(ir)})
	}
	run(200, "validate", good)
	run(200, "validate", unknownKey)
	run(200, "validate", unknownColumn)
	run(200, "execute", good)
	run(422, "execute", unknownColumn)
	analyse := func(question, status, tool string) {
		t.Helper()
		m := send(200, "POST", "/v1/analyses", map[string]any{"datasource_id": ds, "question": question}).json(t)
		if m["status"] != status || tool != "" && !slices.Contains(toolCalls(m), tool) {
			t.Errorf("%s: %v %v", question, m["status"], toolCalls(m))
		}
	}
	analyse("zqxanalysis", "completed", "execute ok")
	analyse("zqxoutage", "incomplete", "")
	executor.err = errors.New("zqxexecutor: postgres://zqxuser:zqxpassword@db/zqxdb")
	run(502, "execute", good)
	analyse("zqxanalysis", "incomplete", "execute error execution_failed")
	broken = true
	send(503, "POST", "/v1/analyses", map[string]any{"datasource_id": ds, "question": "zqxanalysis"})
	run(503, "validate", good)
	broken = false

	send(404, "GET", "/v1/zqxpath?zqxquery=zqx", nil)
	send(404, "GET", "/v1/datasources/zqxid?q=zqx", nil)
	send(400, "POST", "/v1/queries/validate", map[string]any{"zqxfield": "zqx"})
	send(405, "ZQXMETHOD", "/v1/datasources", nil)
	h.do(call{method: "GET", path: "/v1/whoami", key: "qbk_zqxkey.zqxsecret", tenant: "zqxtenant", subject: "zqxsubject"})
	h.do(call{method: "GET", path: "/v1/whoami", key: h.keys.full, tenant: "zqxtenant", subject: "zqxsubject"})
	h.do(call{method: "GET", path: "/v1/whoami", key: h.keys.full, tenant: alpha, subject: "zqx subject"})
	limited := false
	for range 40 {
		limited = limited || h.do(call{method: "GET", path: "/v1/whoami", key: h.keys.full, tenant: alpha}).status == 429
	}
	if !limited {
		t.Error("the rate limit was not reached")
	}

	metrics := o.metrics(t)
	spans, _ := json.Marshal(o.spans.GetSpans())
	points, _ := json.Marshal(metrics)
	// Exemplars have random IDs in base64, which can spell the marker.
	points = regexp.MustCompile(`"(Span|Trace)ID":"[^"]*"`).ReplaceAll(points, nil)
	secret := strings.SplitN(h.keys.full, ".", 2)[1]
	for name, out := range map[string]string{"spans": string(spans), "metrics": string(points), "logs": o.logs.String()} {
		if out == "" {
			t.Errorf("no %s", name)
		}
		lower := strings.ToLower(out)
		for _, private := range []string{marker, alpha, strings.ToLower(secret), "select ", "shop."} {
			if i := strings.Index(lower, private); i >= 0 {
				t.Errorf("%s contain %q: …%s…", name, private, out[max(0, i-200):min(len(out), i+100)])
			}
		}
	}

	// It did go through every stage.
	stages := map[string]bool{}
	for _, s := range o.spans.GetSpans() {
		stages[s.Name] = true
	}
	for _, s := range []telemetry.Stage{telemetry.StageAuthentication, telemetry.StageLoad, telemetry.StageVocabulary, telemetry.StageGeneration,
		telemetry.StageRetrieval, telemetry.StageEmbedding, telemetry.StageVectorSearch, telemetry.StageGraph, telemetry.StageModel,
		telemetry.StageValidation, telemetry.StageCompile, telemetry.StageAudit, telemetry.StageExecution, telemetry.StageAnalysis, telemetry.StageTool} {
		if !stages[string(s)] {
			t.Errorf("no span for %s: %v", s, slices.Collect(maps.Keys(stages)))
		}
	}
	for line := range strings.Lines(o.logs.String()) {
		if strings.Contains(line, `"msg":"http request"`) && (!strings.Contains(line, `"trace_id":"`) || !strings.Contains(line, `"route":"`)) {
			t.Errorf("access log without trace or route: %s", line)
		}
	}
	checkAttributes(t, metrics)
}

// checkAttributes allows only known labels, each with few values.
func checkAttributes(t *testing.T, m metricdata.ResourceMetrics) {
	t.Helper()
	allowed := []string{"stage", "outcome", "http.request.method", "http.route", "http.response.status_code", "error.type",
		"provider", "model", "type", "limit", "reason", "pool", "state", "circuit"}
	raw, _ := json.Marshal(m)
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	values := map[string]map[string]bool{}
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case []any:
			for _, x := range v {
				walk(x)
			}
		case map[string]any:
			if attrs, ok := v["Attributes"].([]any); ok {
				for _, a := range attrs {
					kv := a.(map[string]any)
					key := kv["Key"].(string)
					if !slices.Contains(allowed, key) {
						t.Errorf("unexpected label %q", key)
					}
					if values[key] == nil {
						values[key] = map[string]bool{}
					}
					value, _ := json.Marshal(kv["Value"])
					values[key][string(value)] = true
				}
			}
			for _, x := range v {
				walk(x)
			}
		}
	}
	walk(doc)
	if len(values["stage"]) == 0 || len(values["http.route"]) == 0 {
		t.Fatalf("no labels found: %v", values)
	}
	for key, vs := range values {
		if len(vs) > 25 {
			t.Errorf("label %q has %d values", key, len(vs))
		}
	}
}

// TestModelMetrics: tokens, repairs and outcomes are counted.
func TestModelMetrics(t *testing.T) {
	provider := &llm.FakeProvider{Rules: []llm.Rule{
		{Match: "unknown_column", Reply: envelope("query", goodIR, "", nil)},
		{Match: "", Reply: envelope("query", inventedIR, "", nil)},
	}}
	var o observed
	h := o.harness(t, harnessOpts{engine: intent.New(provider, intent.DefaultConfig())})
	ds := h.createShop(alpha, "shop", "tenant_id")
	if r := h.generate(ds, "discounts"); r.status != 200 {
		t.Fatalf("%d %s", r.status, r.body)
	}
	sums := map[string]int64{}
	for _, sm := range o.metrics(t).ScopeMetrics {
		for _, m := range sm.Metrics {
			if s, ok := m.Data.(metricdata.Sum[int64]); ok {
				for _, p := range s.DataPoints {
					key := m.Name
					for _, name := range []string{"type", "outcome"} {
						if v, ok := p.Attributes.Value(attribute.Key(name)); ok {
							key += " " + v.AsString()
						}
					}
					sums[key] += p.Value
				}
			}
		}
	}
	attempts, perSpan := 0, map[string]int64{}
	for _, s := range o.spans.GetSpans() {
		if s.Name == string(telemetry.StageModel) {
			attempts++
			for _, a := range s.Attributes {
				perSpan[string(a.Key)] += a.Value.AsInt64()
			}
		}
	}
	for key, want := range map[string]int64{"querybridge.model.repairs": 1, "querybridge.generations ok": 1,
		"querybridge.model.tokens input": perSpan["querybridge.model.input_tokens"], "querybridge.model.tokens output": perSpan["querybridge.model.output_tokens"]} {
		if sums[key] != want || want == 0 {
			t.Errorf("%s = %d, want %d (%v)", key, sums[key], want, sums)
		}
	}
	if attempts != 2 {
		t.Errorf("%d spans for 2 model calls", attempts)
	}
}
