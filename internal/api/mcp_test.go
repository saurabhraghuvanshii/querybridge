package api_test

// The MCP server against the real API: what a model on the other side can
// get is what its user may have.

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/saurabhraghuvanshii/querybridge/internal/adapter"
	"github.com/saurabhraghuvanshii/querybridge/internal/mcpserver"
)

type mcpClient struct {
	t *testing.T
	s *mcp.ClientSession
}

func (h *harness) mcp(key, tenant, subject, role string, rows bool) mcpClient {
	h.t.Helper()
	gw := httptest.NewServer(h.handler)
	h.t.Cleanup(gw.Close)
	srv, err := mcpserver.New(context.Background(), mcpserver.Config{GatewayURL: gw.URL, APIKey: key, Tenant: tenant, Subject: subject, Roles: []string{role}, ReturnRows: rows})
	if err != nil {
		h.t.Fatal(err)
	}
	a, b := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(context.Background(), a, nil); err != nil {
		h.t.Fatal(err)
	}
	s, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(context.Background(), b, nil)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = s.Close() })
	return mcpClient{h.t, s}
}

// use calls a tool; a failure is returned as its error code.
func (c mcpClient) use(tool string, args map[string]any) (map[string]any, string) {
	c.t.Helper()
	res, err := c.s.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return nil, "protocol: " + err.Error()
	}
	text := res.Content[0].(*mcp.TextContent).Text
	var m map[string]any
	if err := json.Unmarshal([]byte(text), &m); err != nil {
		c.t.Fatalf("%s: %s", tool, text)
	}
	if res.IsError {
		return m, m["error"].(map[string]any)["code"].(string)
	}
	return m, ""
}

func TestMCP(t *testing.T) {
	x := &fakeExecutor{res: &adapter.Result{Rows: []json.RawMessage{json.RawMessage(`[7,"pending"]`)}}}
	h, _ := analysisHarness(t, x, analysisRules, nil)
	ds := executionShop(h, "shop")
	h.putPolicy(ds, 0, supportPolicy)
	c := h.mcp(h.keys.full, alpha, "9001", "support", true)

	list, code := c.use("list_datasources", nil)
	if code != "" || len(list["datasources"].([]any)) != 1 || list["datasources"].([]any)[0].(map[string]any)["id"] != ds {
		t.Fatalf("%v %s", list, code)
	}
	if d, code := c.use("describe_datasource", map[string]any{"datasource_id": ds}); code != "" || d["capabilities"] == nil || d["can_execute"] != true {
		t.Errorf("%v %s", d, code)
	}
	if b, _ := json.Marshal(list); strings.Contains(string(b), shopRef) || strings.Contains(string(b), "credential") {
		t.Errorf("shows the credential reference: %s", b)
	}

	one, code := c.use("get_schema", map[string]any{"datasource_id": ds, "resource": "shop.orders"})
	b, _ := json.Marshal(one)
	if code != "" || !strings.Contains(string(b), `"status"`) || strings.Contains(string(b), `"tenant_id"`) {
		t.Errorf("%s %s", code, b)
	}
	if _, code := c.use("get_schema", map[string]any{"datasource_id": ds, "resource": "shop.nothing"}); code != "not_found" {
		t.Errorf("%s", code)
	}

	plan, code := c.use("generate_query", map[string]any{"datasource_id": ds, "question": "pending orders"})
	if code != "" || plan["status"] != "ok" || plan["query"] != nil {
		t.Fatalf("%v %s", plan, code)
	}
	run := map[string]any{"datasource_id": ds, "ir": plan["ir"], "plan_id": plan["plan_id"]}
	rows, code := c.use("execute_query", run)
	if code != "" || rows["row_count"] != 1.0 || len(x.calls) != 1 || x.calls[0].Tenant != alpha || x.calls[0].Subject != "9001" {
		t.Fatalf("%v %s %+v", rows, code, x.calls)
	}

	// Another plan under the same id does not run.
	run["ir"] = map[string]any{"version": "qb.ir/v1", "resource": "shop.orders", "limit": 6, "select": []any{map[string]any{"field": map[string]any{"column": "id"}}}}
	if _, code := c.use("execute_query", run); code != "plan_changed" || len(x.calls) != 1 {
		t.Errorf("%s, ran %d", code, len(x.calls))
	}
	// The policy holds, whatever the model asks for.
	hidden, code := c.use("validate_query", map[string]any{"datasource_id": ds, "ir": map[string]any{"version": "qb.ir/v1", "resource": "shop.orders", "limit": 5,
		"select": []any{map[string]any{"field": map[string]any{"column": "total_amount"}}}}})
	if code != "" || hidden["status"] != "invalid" || hidden["plan_id"] != nil || hidden["issues"] == nil {
		t.Errorf("%v %s", hidden, code)
	}

	a, code := c.use("analyze", map[string]any{"datasource_id": ds, "question": "What waits?"})
	if code != "" || a["status"] != "completed" || a["answer"] == nil || a["queries"] != nil {
		t.Errorf("%v %s", a, code)
	}
	ran := len(x.calls)

	// Someone of another tenant cannot find it, even with the id and a plan.
	other := h.mcp(h.keys.full, beta, "9001", "support", true)
	if l, _ := other.use("list_datasources", nil); len(l["datasources"].([]any)) != 0 {
		t.Errorf("%v", l)
	}
	for tool, args := range map[string]map[string]any{
		"describe_datasource": {"datasource_id": ds}, "get_schema": {"datasource_id": ds},
		"generate_query": {"datasource_id": ds, "question": "pending orders"},
		"execute_query":  {"datasource_id": ds, "ir": plan["ir"], "plan_id": plan["plan_id"]},
		"analyze":        {"datasource_id": ds, "question": "What waits?"},
	} {
		if m, code := other.use(tool, args); code != "not_found" {
			t.Errorf("%s: %q %v", tool, code, m)
		}
	}

	// Without the switch the tools that return rows do not exist.
	noRows := h.mcp(h.keys.full, alpha, "9001", "support", false)
	tools, err := noRows.s.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(tools.Tools, func(t *mcp.Tool) bool { return t.Name == "execute_query" || t.Name == "analyze" }) {
		t.Error("rows are offered")
	}
	if _, code := noRows.use("execute_query", run); !strings.HasPrefix(code, "protocol: ") || len(x.calls) != ran {
		t.Errorf("%s, ran %d more", code, len(x.calls)-ran)
	}
}
