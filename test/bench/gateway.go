package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// gateway is a real gateway process with the scripted model provider.
type gateway struct {
	url, addr string
	cmd       *exec.Cmd
	log       string
	key       string
	tenants   []tenant
	client    *http.Client
}

type tenant struct{ name, datasource string }

const (
	benchTenants = 32
	modelDelay   = 200 * time.Millisecond
	benchIR      = `{"version":"qb.ir/v1","resource":"shop.orders","limit":5,"select":[{"field":{"column":"id"}},{"field":{"column":"status"}}],"where":{"op":"eq","field":{"column":"status"},"value":"shipped"}}`
)

// script answers after a delay like a model, and fails for questions that ask for it.
func script(delay time.Duration) []byte {
	answer, _ := json.Marshal(map[string]any{"kind": "query", "ir": benchIR, "question": "", "options": []string{}, "reason": ""})
	raw, _ := json.Marshal(map[string]any{"rules": []any{
		map[string]any{"match": "OUTAGE", "error": "unavailable"},
		map[string]any{"match": "SLOW", "delay_ms": 20_000, "reply": `{}`},
		map[string]any{"match": "", "delay_ms": delay.Milliseconds(), "reply": string(answer)},
	}})
	return raw
}

// startGateway starts the binary with env on top of the bench defaults and
// gives every tenant a datasource with the shop schema and a policy.
func (b *bench) startGateway(dir string, delay time.Duration, env ...string) (*gateway, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	g := &gateway{url: "http://" + addr, addr: addr, log: filepath.Join(dir, "gateway.log"),
		client: &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{MaxIdleConns: 2048, MaxIdleConnsPerHost: 2048}}}
	keys, scriptFile := filepath.Join(dir, "keys.json"), filepath.Join(dir, "script.json")
	_ = os.Remove(keys)
	if err := os.WriteFile(scriptFile, script(delay), 0o600); err != nil {
		return nil, err
	}
	args := []string{"keygen", "-keys-file", keys, "-app", "bench"}
	for i := range benchTenants {
		g.tenants = append(g.tenants, tenant{name: fmt.Sprintf("bench_%03d", i)})
		args = append(args, "-tenant", g.tenants[i].name)
	}
	for _, s := range []string{"datasources:read", "datasources:write", "query:generate", "schema:read", "schema:write", "policy:read", "policy:write"} {
		args = append(args, "-scope", s)
	}
	key, err := exec.Command(b.gateway, args...).Output()
	if err != nil {
		return nil, fmt.Errorf("keygen: %w", err)
	}
	g.key = strings.TrimSpace(string(key))
	logFile, err := os.Create(g.log)
	if err != nil {
		return nil, err
	}
	defer logFile.Close()
	g.cmd = exec.Command(b.gateway, "serve")
	g.cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "QB_HTTP_ADDR=" + addr, "QB_API_KEYS_FILE=" + keys, "QB_METADATA_DATABASE_URL=" + b.meta,
		"QB_ENGINE=model", "QB_LLM_PROVIDER=fake", "QB_LLM_FAKE_SCRIPT=" + scriptFile, "QB_RATE_LIMIT=0", "QB_GENERATION_RATE_LIMIT=0"}, env...)
	g.cmd.Stdout, g.cmd.Stderr = logFile, logFile
	if err := g.cmd.Start(); err != nil {
		return nil, err
	}
	for range 100 {
		if status, _, err := g.do(b.ctx, http.MethodGet, "/readyz", "", nil); err == nil && status == http.StatusOK {
			return g, g.register(b.ctx)
		}
		time.Sleep(100 * time.Millisecond)
	}
	g.stop()
	raw, _ := os.ReadFile(g.log)
	return nil, fmt.Errorf("gateway not ready: %s", raw)
}

func (g *gateway) stop() {
	_ = g.cmd.Process.Signal(syscall.SIGTERM)
	_ = g.cmd.Wait()
}

func (g *gateway) register(ctx context.Context) error {
	snapshot, err := os.ReadFile("test/integration/testdata/shop_schema.golden.json")
	if err != nil {
		return err
	}
	send := func(tenant, method, path string, body []byte, out any) error {
		status, raw, err := g.do(ctx, method, path, tenant, body)
		if err == nil && status >= 300 {
			err = fmt.Errorf("%s %s: %d %s", method, path, status, raw)
		}
		if err == nil && out != nil {
			err = json.Unmarshal(raw, out)
		}
		return err
	}
	for i := range g.tenants {
		t := &g.tenants[i]
		var ds struct {
			ID string `json:"id"`
		}
		body := fmt.Sprintf(`{"name":"bench-%d","kind":"postgresql","tenant_column":"tenant_id"}`, time.Now().UnixNano())
		if err := send(t.name, http.MethodPost, "/v1/datasources", []byte(body), &ds); err != nil {
			return err
		}
		t.datasource = ds.ID
		if err := send(t.name, http.MethodPost, "/v1/datasources/"+ds.ID+"/schema/snapshots", snapshot, nil); err != nil {
			return err
		}
		if err := send(t.name, http.MethodPut, "/v1/datasources/"+ds.ID+"/policy",
			[]byte(`{"revision":0,"policy":{"format":"qb.policy/v1","rules":[{"id":"all","roles":["*"],"resources":{"*":{"columns":["*"]}}}]}}`), nil); err != nil {
			return err
		}
	}
	return nil
}

func (g *gateway) do(ctx context.Context, method, path, tenant string, body []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, g.url+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	if tenant != "" {
		req.Header.Set("Authorization", "Bearer "+g.key)
		req.Header.Set("QB-Tenant", tenant)
		req.Header.Set("QB-Subject", "bench")
		req.Header.Set("QB-Roles", "analyst")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := g.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	return res.StatusCode, raw, err
}

func (g *gateway) generate(ctx context.Context, t tenant, question string) (int, []byte, error) {
	return g.do(ctx, http.MethodPost, "/v1/queries/generate", t.name, fmt.Appendf(nil, `{"datasource_id":%q,"question":%q}`, t.datasource, question))
}

func (g *gateway) validate(ctx context.Context, t tenant) (int, []byte, error) {
	return g.do(ctx, http.MethodPost, "/v1/queries/validate", t.name, fmt.Appendf(nil, `{"datasource_id":%q,"ir":%s}`, t.datasource, benchIR))
}

// rss returns the gateway's resident and peak memory in MiB, and its CPU time.
func (g *gateway) usage() (rss, peak float64, cpu time.Duration) {
	dir := "/proc/" + strconv.Itoa(g.cmd.Process.Pid)
	mib := func(key string) float64 {
		kb, _ := strconv.ParseFloat(strings.TrimSuffix(procField(dir+"/status", key), " kB"), 64)
		return float64(int(kb/1024*10)) / 10
	}
	raw, _ := os.ReadFile(dir + "/stat")
	if _, rest, ok := strings.Cut(string(raw), ") "); ok {
		if f := strings.Fields(rest); len(f) > 12 {
			u, _ := strconv.Atoi(f[11])
			s, _ := strconv.Atoi(f[12])
			cpu = time.Duration(u+s) * 10 * time.Millisecond // USER_HZ is 100
		}
	}
	return mib("VmRSS"), mib("VmHWM"), cpu
}

// resetPeak lets VmHWM start again at the present size.
func (g *gateway) resetPeak() {
	_ = os.WriteFile("/proc/"+strconv.Itoa(g.cmd.Process.Pid)+"/clear_refs", []byte("5"), 0)
}

func isCanceled(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}
