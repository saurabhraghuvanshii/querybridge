package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

const dsID = "ds_0123456789abcdef0123456789abcdef"

// stub is a gateway with fixed answers. Tests against the real API are in
// internal/api/mcp_test.go.
type stub struct {
	answers map[string]func(w http.ResponseWriter, r *http.Request)
	seen    []string // method, path and body
}

func (s *stub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	s.seen = append(s.seen, r.Method+" "+r.URL.String()+" "+string(b))
	if f := s.answers[r.URL.Path]; f != nil {
		f(w, r)
		return
	}
	w.WriteHeader(http.StatusTeapot)
}

func text(body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }
}

const allScopes = `{"scopes":["datasources:read","schema:read","query:generate","query:execute","analysis:run"],"execution_enabled":true,"analysis_enabled":true}`

func connect(t *testing.T, s *stub, whoami string, edit func(*Config)) (*mcp.ClientSession, error) {
	t.Helper()
	if s.answers == nil {
		s.answers = map[string]func(http.ResponseWriter, *http.Request){}
	}
	if whoami != "" {
		s.answers["/v1/whoami"] = text(whoami)
	}
	gw := httptest.NewServer(s)
	t.Cleanup(gw.Close)
	c := Config{GatewayURL: gw.URL, APIKey: "secret-key", Tenant: "acme", Subject: "u1", Roles: []string{"a", "b"}, ReturnRows: true, Timeout: 5 * time.Second}
	if edit != nil {
		edit(&c)
	}
	srv, err := New(context.Background(), c)
	if err != nil {
		return nil, err
	}
	a, b := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(context.Background(), a, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(context.Background(), b, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs, nil
}

func names(t *testing.T, cs *mcp.ClientSession) []string {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, tool := range res.Tools {
		out = append(out, tool.Name)
	}
	slices.Sort(out)
	return out
}

func use(t *testing.T, cs *mcp.ClientSession, tool, args string) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: json.RawMessage(args)})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	return res.Content[0].(*mcp.TextContent).Text, res.IsError
}

func TestOnlyUsableToolsAreOffered(t *testing.T) {
	read := []string{ToolDescribe, ToolListDatasources}
	plan := []string{ToolDescribe, ToolGenerate, ToolGetSchema, ToolListDatasources, ToolValidate}
	for _, tc := range []struct {
		name, whoami string
		rows         bool
		want         []string
	}{
		{"everything", allScopes, true, append([]string{ToolAnalyze, ToolExecute}, plan...)},
		{"rows are off", allScopes, false, plan},
		{"the gateway does not execute", strings.Replace(allScopes, `"execution_enabled":true,"analysis_enabled":true`, `"execution_enabled":false`, 1), true, plan},
		{"no execute scope", strings.Replace(allScopes, `"query:execute",`, "", 1), true, plan},
		{"read only", `{"scopes":["datasources:read"],"execution_enabled":true,"analysis_enabled":true}`, true, read},
		{"nothing", `{"scopes":[]}`, true, nil},
	} {
		cs, err := connect(t, &stub{}, tc.whoami, func(c *Config) { c.ReturnRows = tc.rows })
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(tc.want)
		if tc.name == "nothing" { // the capability itself is missing then
			if res, err := cs.ListTools(context.Background(), nil); err == nil && len(res.Tools) > 0 {
				t.Errorf("nothing: %v", res.Tools)
			}
			continue
		}
		if got := names(t, cs); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}

// TestSchemas: every tool lists its arguments, allows no other, and none of
// them could carry an identity, SQL, or an address.
func TestSchemas(t *testing.T) {
	cs, err := connect(t, &stub{}, allScopes, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		ToolListDatasources: "cursor",
		ToolDescribe:        "datasource_id*",
		ToolGetSchema:       "datasource_id* resource",
		ToolGenerate:        "datasource_id* max_rows question*",
		ToolValidate:        "datasource_id* ir*",
		ToolExecute:         "datasource_id* ir* plan_id*",
		ToolAnalyze:         "datasource_id* question*",
	}
	for _, tool := range res.Tools {
		b, _ := json.Marshal(tool.InputSchema)
		var s struct {
			Properties map[string]struct {
				Type        any    `json:"type"`
				Description string `json:"description"`
			}
			Required []string
			Extra    any `json:"additionalProperties"`
		}
		if err := json.Unmarshal(b, &s); err != nil {
			t.Fatal(err)
		}
		var args []string
		for p, d := range s.Properties {
			if d.Description == "" {
				t.Errorf("%s.%s has no description", tool.Name, p)
			}
			if p == "ir" && d.Type != "object" {
				t.Errorf("%s.ir is %v", tool.Name, d.Type)
			}
			if slices.Contains(s.Required, p) {
				p += "*"
			}
			args = append(args, p)
		}
		slices.Sort(args)
		if got := strings.Join(args, " "); got != want[tool.Name] || s.Extra == nil || s.Extra == true {
			t.Errorf("%s: %q, additionalProperties %v", tool.Name, got, s.Extra)
		}
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Errorf("%s is not marked read-only", tool.Name)
		}
	}
}

func TestArgumentsAreRefused(t *testing.T) {
	s := &stub{}
	cs, err := connect(t, s, allScopes, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.seen = nil
	for _, tc := range [][2]string{
		{ToolGenerate, `{"datasource_id":"` + dsID + `","question":"q","tenant":"beta"}`},
		{ToolGenerate, `{"datasource_id":"` + dsID + `","question":"q","sql":"SELECT 1"}`},
		{ToolGenerate, `{"datasource_id":"` + dsID + `"}`},
		{ToolValidate, `{"datasource_id":"` + dsID + `","ir":"SELECT 1"}`},
		{ToolExecute, `{"datasource_id":"` + dsID + `","ir":{}}`},
		{ToolExecute, `{"datasource_id":"` + dsID + `","ir":{},"plan_id":""}`},
		{ToolDescribe, `{"datasource_id":"../whoami"}`},
		{ToolGetSchema, `{"datasource_id":"` + dsID + `?x=1"}`},
	} {
		if out, isErr := use(t, cs, tc[0], tc[1]); !isErr {
			t.Errorf("%s %s: %s", tc[0], tc[1], out)
		}
	}
	if len(s.seen) != 0 {
		t.Errorf("reached the gateway: %v", s.seen)
	}
}

func TestRequests(t *testing.T) {
	var header http.Header
	s := &stub{answers: map[string]func(http.ResponseWriter, *http.Request){
		"/v1/queries/validate": func(w http.ResponseWriter, r *http.Request) {
			header = r.Header
			text(`{"valid":true,"plan_id":"p","ir":{"limit":9007199254740993},"query":{"text":"WHERE tenant_id = $1","params":[{"value":"acme"}],"columns":[]},"policy":{"revision":3},"warnings":[]}`)(w, r)
		},
	}}
	cs, err := connect(t, s, allScopes, nil)
	if err != nil {
		t.Fatal(err)
	}
	args := `{"datasource_id":"` + dsID + `","ir":{"value":9007199254740993,"d":0.10}}`
	out, isErr := use(t, cs, ToolValidate, args)
	if isErr || !strings.Contains(out, "9007199254740993") {
		t.Errorf("%s", out)
	}
	if strings.Contains(out, "tenant_id") || strings.Contains(out, "acme") || strings.Contains(out, "revision") {
		t.Errorf("shows the compiled query: %s", out)
	}
	if last := s.seen[len(s.seen)-1]; !strings.Contains(last, `9007199254740993`) || !strings.Contains(last, "0.10") {
		t.Errorf("numbers changed: %s", last)
	}
	if header.Get("Authorization") != "Bearer secret-key" || header.Get("QB-Tenant") != "acme" || header.Get("QB-Subject") != "u1" ||
		header.Get("QB-Roles") != "a,b" || header.Get("QB-API-Version") != "1" {
		t.Errorf("%v", header)
	}
	cs, err = connect(t, s, allScopes, func(c *Config) { c.ReturnQuery = true })
	if err != nil {
		t.Fatal(err)
	}
	if out, _ := use(t, cs, ToolValidate, args); !strings.Contains(out, "tenant_id") {
		t.Errorf("ReturnQuery has no effect: %s", out)
	}
}

func TestResultsAreBounded(t *testing.T) {
	row := `["` + strings.Repeat("x", 1000) + `"]`
	s := &stub{answers: map[string]func(http.ResponseWriter, *http.Request){
		"/v1/queries/execute":  text(`{"columns":[],"rows":[` + strings.Repeat(row+",", 999) + row + `],"row_count":1000,"truncated":false,"warnings":[]}`),
		"/v1/queries/generate": text(`{"status":"ok","ir":{"x":"` + strings.Repeat("x", maxResultBytes) + `"}}`),
	}}
	cs, err := connect(t, s, allScopes, nil)
	if err != nil {
		t.Fatal(err)
	}
	out, isErr := use(t, cs, ToolExecute, `{"datasource_id":"`+dsID+`","ir":{},"plan_id":"p"}`)
	var m struct {
		Rows      []any
		RowCount  int `json:"row_count"`
		Truncated bool
	}
	if err := json.Unmarshal([]byte(out), &m); err != nil || isErr || !m.Truncated || m.RowCount != len(m.Rows) || m.RowCount == 0 || m.RowCount == 1000 {
		t.Errorf("%v %v %d rows, truncated %v", err, isErr, m.RowCount, m.Truncated)
	}
	if out, isErr := use(t, cs, ToolGenerate, `{"datasource_id":"`+dsID+`","question":"q"}`); !isErr || !strings.Contains(out, codeTooLarge) {
		t.Errorf("%.100s", out)
	}
}

// TestLargeSchema: every table can be found, however long its description is.
func TestLargeSchema(t *testing.T) {
	var eff schema.Effective
	for i := range 2000 {
		eff.Resources = append(eff.Resources, schema.EffectiveResource{Resource: schema.Resource{ID: fmt.Sprintf("s.t%04d", i), Description: strings.Repeat("d", 2000)}})
	}
	for i := range 300 {
		eff.Resources[0].Columns = append(eff.Resources[0].Columns, schema.EffectiveColumn{Column: schema.Column{Name: fmt.Sprintf("c%d", i), Category: schema.CategoryText, Description: strings.Repeat("d", 2000)}})
	}
	body, _ := json.Marshal(eff)
	cs, err := connect(t, &stub{answers: map[string]func(http.ResponseWriter, *http.Request){"/v1/datasources/" + dsID + "/schema": text(string(body)),
		"/v1/datasources/" + dsID: text(`{"id":"` + dsID + `","kind":"postgresql"}`),
		"/v1/queries/generate": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(422)
			_, _ = io.WriteString(w, `{"error":{"code":"invalid_request","message":"`+strings.Repeat("m", maxResultBytes)+`"}}`)
		}}}, allScopes, nil)
	if err != nil {
		t.Fatal(err)
	}
	out, isErr := use(t, cs, ToolGetSchema, `{"datasource_id":"`+dsID+`"}`)
	if isErr || !strings.Contains(out, "s.t0000") || !strings.Contains(out, "s.t1999") || !strings.Contains(out, `"not_listed":0`) {
		t.Errorf("%v %.200s", isErr, out)
	}
	out, isErr = use(t, cs, ToolGetSchema, `{"datasource_id":"`+dsID+`","resource":"s.t0000"}`)
	if isErr || !strings.Contains(out, `"c299"`) {
		t.Errorf("%v %.200s", isErr, out)
	}
	if out, isErr = use(t, cs, ToolGenerate, `{"datasource_id":"`+dsID+`","question":"q"}`); !isErr || len(out) > 1000 {
		t.Errorf("an error of %d bytes", len(out))
	}
}

func TestFailures(t *testing.T) {
	elsewhere := 0
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { elsewhere++ }))
	defer other.Close()
	args := `{"datasource_id":"` + dsID + `","question":"q"}`
	for _, tc := range []struct {
		name  string
		reply func(http.ResponseWriter, *http.Request)
		want  []string
	}{
		{"a gateway error", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(429)
			_, _ = io.WriteString(w, `{"error":{"code":"rate_limited","message":"slow down","request_id":"req_1"}}`)
		}, []string{"rate_limited", "slow down", "req_1", `"7"`}},
		{"a proxy's page", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(502)
			_, _ = io.WriteString(w, "<html>internal-host")
		}, []string{codeUnreachable, "502"}},
		{"a redirect", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
		}, []string{codeUnreachable, "307"}},
		{"not JSON", text("hello"), []string{codeUnreachable}},
		{"a broken connection", func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, []string{codeUnreachable}},
	} {
		cs, err := connect(t, &stub{answers: map[string]func(http.ResponseWriter, *http.Request){"/v1/queries/generate": tc.reply}}, allScopes, nil)
		if err != nil {
			t.Fatal(err)
		}
		out, isErr := use(t, cs, ToolGenerate, args)
		if !isErr {
			t.Errorf("%s: %s", tc.name, out)
		}
		for _, w := range tc.want {
			if !strings.Contains(out, w) {
				t.Errorf("%s: no %q in %s", tc.name, w, out)
			}
		}
		for _, secret := range []string{"secret-key", "127.0.0.1", "internal-host"} {
			if strings.Contains(out, secret) {
				t.Errorf("%s: %q in %s", tc.name, secret, out)
			}
		}
	}
	if elsewhere != 0 {
		t.Error("followed a redirect")
	}
}

func TestCancellation(t *testing.T) {
	entered, gone := make(chan struct{}), make(chan struct{})
	s := &stub{answers: map[string]func(http.ResponseWriter, *http.Request){"/v1/analyses": func(_ http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
		close(gone)
	}}}
	cs, err := connect(t, s, allScopes, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-entered; cancel() }()
	_, _ = cs.CallTool(ctx, &mcp.CallToolParams{Name: ToolAnalyze, Arguments: json.RawMessage(`{"datasource_id":"` + dsID + `","question":"q"}`)})
	select {
	case <-gone:
	case <-time.After(3 * time.Second):
		t.Error("the gateway request went on after the client cancelled")
	}
}

func TestStart(t *testing.T) {
	refused := &stub{answers: map[string]func(http.ResponseWriter, *http.Request){"/v1/whoami": func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(401)
		_, _ = io.WriteString(w, `{"error":{"code":"unauthenticated","message":"invalid API key"}}`)
	}}}
	if _, err := connect(t, refused, "", nil); err == nil || !strings.Contains(err.Error(), "unauthenticated") || strings.Contains(err.Error(), "secret-key") {
		t.Errorf("%v", err)
	}
	for _, u := range []string{"", "http://gateway.example", "ftp://127.0.0.1", "https://user:pw@gateway.example", "https://gateway.example?x=1", "http://127.0.0.1.example"} {
		if checkGatewayURL(u) == nil {
			t.Errorf("%q accepted", u)
		}
	}
	for _, u := range []string{"https://gateway.example/base", "http://localhost:8080", "http://[::1]:8080"} {
		if err := checkGatewayURL(u); err != nil {
			t.Errorf("%q: %v", u, err)
		}
	}
	if _, err := connect(t, &stub{}, allScopes, func(c *Config) { c.Subject = "" }); err == nil {
		t.Error("no subject accepted")
	}
}
