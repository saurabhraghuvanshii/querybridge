// Command domains shows one gateway serving three kinds of datasource to an
// MCP client: a shop in PostgreSQL, the same shop behind the enterprise
// filter language EFL, and a Kubernetes cluster (package kubernetes, an
// adapter of this repository that the standalone gateway does not contain).
//
//	make up && make demo-domains
//
// It is a host application: it embeds the gateway, registers the datasources
// and their policies, starts querybridge-mcp as an MCP client would, and
// calls its tools. Everything is synthetic. The "model" is a script with
// fixed answers and the cluster is a stand-in, so this shows the path of a
// question, not how well a model answers.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/saurabhraghuvanshii/querybridge/examples/adapters/kubernetes"
	"github.com/saurabhraghuvanshii/querybridge/examples/adapters/kubernetes/standin"
	"github.com/saurabhraghuvanshii/querybridge/pkg/adapter"
	"github.com/saurabhraghuvanshii/querybridge/pkg/querybridge"
)

const tenant, other = "alpha_outfitters", "beta_books"

// The scripted answers: question to qb.ir/v1.
var script = map[string]string{
	"How many orders are in each status?": `{"version":"qb.ir/v1","resource":"shop.orders","limit":10,"group_by":[{"field":{"column":"status"}}],` +
		`"aggregates":[{"fn":"count","as":"orders"}],"order_by":[{"ref":"orders","direction":"desc"},{"ref":"status"}]}`,
	"Which orders are paid but not shipped?": `{"version":"qb.ir/v1","resource":"shop.orders","limit":5,"select":[{"field":{"column":"id"}},{"field":{"column":"total_amount"}}],` +
		`"where":{"op":"eq","field":{"column":"status"},"value":"paid"},"order_by":[{"field":{"column":"id"}}]}`,
	"Which pods have failed?": `{"version":"qb.ir/v1","resource":"cluster.pods","limit":20,"select":[{"field":{"column":"name"}},{"field":{"column":"app"}},{"field":{"column":"node"}}],` +
		`"where":{"op":"eq","field":{"column":"phase"},"value":"Failed"}}`,
}

type domain struct {
	name, question string
	register       map[string]any
	snapshot       []byte
	tables         []string // readable by role analyst
}

func main() {
	server := flag.String("mcp", "bin/querybridge-mcp", "the MCP server's binary")
	snapshot := flag.String("shop-schema", "test/integration/testdata/shop_schema.golden.json", "schema snapshot of the synthetic shop")
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := run(ctx, *server, *snapshot, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "domains:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, server, snapshot string, out io.Writer) error {
	key := os.Getenv("QB_API_KEY")
	if key == "" {
		return errors.New("QB_API_KEY is required (a key with the write scopes, such as .local/dev-api-key)")
	}
	shop, err := os.ReadFile(snapshot)
	if err != nil {
		return err
	}
	base, stop, err := startGateway(ctx)
	if err != nil {
		return err
	}
	defer stop()
	api := &host{base: base, key: key}
	cluster := standin.New()
	k8s := httptest.NewServer(cluster)
	defer k8s.Close()

	domains := []domain{
		{name: "domains-shop", question: "How many orders are in each status?", snapshot: shop, tables: []string{"shop.orders"},
			register: map[string]any{"kind": "postgresql", "tenant_column": "tenant_id", "mode": "execution", "credential_ref": "env:QB_DSN_ALPHA_OUTFITTERS__SHOP",
				"description": "Online shop (PostgreSQL)"}},
		{name: "domains-legacy", question: "Which orders are paid but not shipped?", snapshot: shop, tables: []string{"shop.orders"},
			register: map[string]any{"kind": "efl", "tenant_column": "tenant_id", "description": "Order archive with its own filter language (EFL)"}},
		{name: "domains-cluster", question: "Which pods have failed?", snapshot: kubernetes.DemoSnapshot, tables: []string{"cluster.pods", "cluster.deployments"},
			register: map[string]any{"kind": "kubernetes", "tenant_column": "namespace", "description": "Kubernetes cluster"}},
	}
	ids := map[string]string{}
	for _, d := range domains {
		if ids[d.name], err = api.ensure(ctx, d); err != nil {
			return fmt.Errorf("%s: %w", d.name, err)
		}
	}

	client, err := startMCP(ctx, server, base, key, tenant)
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()
	tools, err := client.ListTools(ctx, nil)
	if err != nil {
		return err
	}
	var names []string
	for _, t := range tools.Tools {
		names = append(names, t.Name)
	}
	_, _ = fmt.Fprintf(out, "tools: %s\n", strings.Join(names, ", "))

	for _, d := range domains {
		id := ids[d.name]
		_, _ = fmt.Fprintf(out, "\n## %s\nquestion: %s\n", d.register["description"], d.question)
		plan, err := use(ctx, client, "generate_query", map[string]any{"datasource_id": id, "question": d.question})
		if err != nil {
			return err
		}
		if plan["status"] != "ok" || plan["simulated"] != true {
			return fmt.Errorf("%s: unexpected plan %v", d.name, plan)
		}
		show(out, "plan", plan["ir"])
		if d.register["mode"] == "execution" {
			res, err := use(ctx, client, "execute_query", map[string]any{"datasource_id": id, "ir": plan["ir"], "plan_id": plan["plan_id"]})
			if err != nil {
				return err
			}
			show(out, "rows from the gateway", res["rows"])
			continue
		}
		// The gateway compiles these but does not run them. The host fetches
		// the compiled text itself; the model behind the MCP client never
		// sees it.
		q, err := api.compile(ctx, id, plan["ir"])
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "%s: %s\n", q.Dialect, q.Text)
		show(out, "parameters", q.Parameters)
		if d.register["kind"] != "kubernetes" {
			_, _ = fmt.Fprintln(out, "not run: this repository has no EFL service")
			continue
		}
		rows, uri, err := list(ctx, k8s.URL, q)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "request of the host: GET %s\n", uri)
		show(out, "rows from the stand-in cluster", rows)
		for _, r := range rows {
			if r[0] == "secret-project" {
				return errors.New("a pod of another tenant was returned")
			}
		}
	}

	_, _ = fmt.Fprintln(out, "\n## What is refused")
	count := map[string]any{"version": "qb.ir/v1", "resource": "cluster.pods", "limit": 1, "aggregates": []any{map[string]any{"fn": "count", "as": "n"}}}
	res, err := use(ctx, client, "validate_query", map[string]any{"datasource_id": ids["domains-cluster"], "ir": count})
	if err != nil {
		return err
	}
	if res["status"] != "invalid" {
		return errors.New("the cluster accepted an aggregate")
	}
	show(out, "counting pods, which the Kubernetes API cannot do", res["issues"])
	_, err = use(ctx, client, "execute_query", map[string]any{"datasource_id": ids["domains-shop"], "ir": count})
	if err == nil {
		return errors.New("a plan without plan_id ran")
	}
	_, _ = fmt.Fprintf(out, "running a query that was never planned: %v\n", err)
	stranger, err := startMCP(ctx, server, base, key, other)
	if err != nil {
		return err
	}
	defer func() { _ = stranger.Close() }()
	if _, err = use(ctx, stranger, "get_schema", map[string]any{"datasource_id": ids["domains-shop"]}); err == nil {
		return errors.New("another tenant read the schema")
	}
	_, _ = fmt.Fprintf(out, "another tenant with the same id: %v\n", err)
	return nil
}

// startGateway runs a gateway with the Kubernetes adapter on a loopback port.
func startGateway(ctx context.Context) (string, func(), error) {
	k8s, err := kubernetes.New(kubernetes.DemoResources())
	if err != nil {
		return "", nil, err
	}
	dir, err := os.MkdirTemp("", "querybridge-domains")
	if err != nil {
		return "", nil, err
	}
	rules := []map[string]string{}
	for q, ir := range script {
		reply, _ := json.Marshal(map[string]any{"kind": "query", "ir": ir, "question": "", "options": []string{}, "reason": ""})
		rules = append(rules, map[string]string{"match": q, "reply": string(reply)})
	}
	b, _ := json.Marshal(map[string]any{"rules": rules})
	file := filepath.Join(dir, "script.json")
	if err := os.WriteFile(file, b, 0o600); err != nil {
		return "", nil, err
	}
	fixed := map[string]string{"QB_ENGINE": "model", "QB_LLM_PROVIDER": "fake", "QB_LLM_FAKE_SCRIPT": file,
		"QB_EXECUTION": "enabled", "QB_REQUIRE_POLICY": "true"}
	gw, err := querybridge.New(ctx, querybridge.Options{
		Settings: func(name string) (string, bool) {
			if v, ok := fixed[name]; ok {
				return v, true
			}
			return os.LookupEnv(name)
		},
		Logger:   slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})),
		Adapters: []adapter.Adapter{k8s},
	})
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, err
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		gw.Close()
		_ = os.RemoveAll(dir)
		return "", nil, err
	}
	srv := &http.Server{Handler: gw.Handler(), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(l) }()
	return "http://" + l.Addr().String(), func() { _ = srv.Close(); gw.Close(); _ = os.RemoveAll(dir) }, nil
}

func startMCP(ctx context.Context, server, gateway, key, tenant string) (*mcp.ClientSession, error) {
	cmd := exec.CommandContext(ctx, server)
	cmd.Env = []string{"QB_MCP_GATEWAY_URL=" + gateway, "QB_API_KEY=" + key, "QB_MCP_TENANT=" + tenant,
		"QB_MCP_SUBJECT=demo", "QB_MCP_ROLES=analyst", "QB_MCP_RETURN_ROWS=true"}
	cmd.Stderr = os.Stderr
	return mcp.NewClient(&mcp.Implementation{Name: "domains-demo", Version: "1"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
}

func use(ctx context.Context, s *mcp.ClientSession, tool string, args map[string]any) (map[string]any, error) {
	res, err := s.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return nil, err
	}
	text, _ := res.Content[0].(*mcp.TextContent)
	if res.IsError {
		return nil, errors.New(text.Text)
	}
	var m map[string]any
	return m, json.Unmarshal([]byte(text.Text), &m)
}

func show(out io.Writer, what string, v any) {
	b, _ := json.Marshal(v)
	_, _ = fmt.Fprintf(out, "%s: %s\n", what, b)
}

// host calls the gateway's API as the application that embeds it.
type host struct{ base, key string }

func (h *host) call(ctx context.Context, method, path string, in, out any) error {
	var body []byte
	if raw, ok := in.([]byte); ok {
		body = raw
	} else if in != nil {
		body, _ = json.Marshal(in)
	}
	req, err := http.NewRequestWithContext(ctx, method, h.base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	for k, v := range map[string]string{"Authorization": "Bearer " + h.key, "QB-Tenant": tenant, "QB-Subject": "demo", "QB-Roles": "analyst", "Content-Type": "application/json"} {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s %s: %d %s", method, path, resp.StatusCode, b)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}

// ensure registers d with its schema and policy, or finds it.
func (h *host) ensure(ctx context.Context, d domain) (string, error) {
	var all struct {
		Items []struct{ ID, Name string }
	}
	if err := h.call(ctx, "GET", "/v1/datasources?limit=100", nil, &all); err != nil {
		return "", err
	}
	id := ""
	for _, i := range all.Items {
		if i.Name == d.name {
			id = i.ID
		}
	}
	if id == "" {
		var created struct{ ID string }
		d.register["name"] = d.name
		if err := h.call(ctx, "POST", "/v1/datasources", d.register, &created); err != nil {
			return "", err
		}
		id = created.ID
	}
	if err := h.call(ctx, "POST", "/v1/datasources/"+id+"/schema/snapshots", d.snapshot, nil); err != nil {
		return "", err
	}
	var policy struct{ Revision int }
	if err := h.call(ctx, "GET", "/v1/datasources/"+id+"/policy", nil, &policy); err != nil {
		return "", err
	}
	if policy.Revision > 0 {
		return id, nil
	}
	resources := map[string]any{}
	for _, t := range d.tables {
		resources[t] = map[string]any{"columns": []string{"*"}}
	}
	return id, h.call(ctx, "PUT", "/v1/datasources/"+id+"/policy", map[string]any{"revision": 0, "policy": map[string]any{
		"format": "qb.policy/v1", "rules": []any{map[string]any{"id": "analysts", "roles": []string{"analyst"}, "resources": resources}}}}, nil)
}

type compiled struct {
	Dialect    string          `json:"dialect"`
	Text       string          `json:"text"`
	Parameters []adapter.Param `json:"parameters"`
}

func (h *host) compile(ctx context.Context, id string, ir any) (*compiled, error) {
	var res struct {
		Valid bool
		Query *compiled
	}
	if err := h.call(ctx, "POST", "/v1/queries/validate", map[string]any{"datasource_id": id, "ir": ir}, &res); err != nil {
		return nil, err
	}
	if !res.Valid || res.Query == nil {
		return nil, errors.New("the plan is not valid")
	}
	return res.Query, nil
}

// list sends a compiled query to the cluster.
func list(ctx context.Context, cluster string, q *compiled) ([][]any, string, error) {
	uri, columns, err := kubernetes.Bind(q.Text, q.Parameters)
	if err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cluster+uri, nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	var l struct{ Items []map[string]any }
	if err := json.NewDecoder(resp.Body).Decode(&l); err != nil || resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("the cluster answered %d (%v)", resp.StatusCode, err)
	}
	rows := make([][]any, len(l.Items))
	for i, item := range l.Items {
		rows[i] = kubernetes.Row(item, columns)
	}
	return rows, uri, nil
}
