package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// FailureResult is what clients saw in one phase of an outage.
type FailureResult struct {
	Run     int    `json:"run"`
	Failure string `json:"failure"`
	Phase   string `json:"phase"`
	// Answers counts responses by status and error code.
	Answers    map[string]int `json:"answers"`
	RetryAfter []string       `json:"retry_after,omitempty"`
	Latency    Latency        `json:"latency"`
}

type failureRun struct {
	b   *bench
	g   *gateway
	run int
	out *[]FailureResult
}

func (b *bench) failures() (any, []string, error) {
	dir, err := os.MkdirTemp("", "qb-bench-")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(dir)
	// The cooldown is short to see a recovery; everything else is the default.
	const cooldown = 3 * time.Second
	g, err := b.startGateway(dir, 0, "QB_BREAKER_COOLDOWN="+cooldown.String())
	if err != nil {
		return nil, nil, err
	}
	defer g.stop()
	var out []FailureResult
	for run := 1; run <= b.runs; run++ {
		f := failureRun{b, g, run, &out}
		for _, test := range []func() error{func() error { return f.provider(cooldown) }, f.metadataDown, f.poolExhausted, f.slowClients} {
			if err := test(); err != nil {
				raw, _ := os.ReadFile(g.log)
				return nil, nil, fmt.Errorf("%w\n%s", err, raw[max(0, len(raw)-2000):])
			}
		}
	}
	return out, []string{
		"limits, breaker and deadlines have their defaults, except the breaker's cooldown of " + cooldown.String(),
		"the provider is scripted: during its outage it fails at once, so the latency of the first failures is retries and waiting between them",
	}, nil
}

func (f failureRun) phase(failure, phase string, n, parallel int, send func(i int) (*http.Response, error)) {
	r := FailureResult{Run: f.run, Failure: failure, Phase: phase, Answers: map[string]int{}}
	var mu sync.Mutex
	var took []time.Duration
	seen := map[string]bool{}
	next := make(chan int)
	var wg sync.WaitGroup
	for range parallel {
		wg.Go(func() {
			for i := range next {
				start := time.Now()
				res, err := send(i)
				answer, after := "no answer", ""
				if err == nil {
					var body struct {
						Error struct {
							Code string `json:"code"`
						} `json:"error"`
					}
					raw, _ := io.ReadAll(res.Body)
					_ = res.Body.Close()
					_ = json.Unmarshal(raw, &body)
					answer, after = strings.TrimSpace(fmt.Sprintf("%d %s", res.StatusCode, body.Error.Code)), res.Header.Get("Retry-After")
				}
				mu.Lock()
				took = append(took, time.Since(start))
				r.Answers[answer]++
				if after != "" && !seen[after] {
					seen[after] = true
					r.RetryAfter = append(r.RetryAfter, after)
				}
				mu.Unlock()
			}
		})
	}
	for i := range n {
		next <- i
	}
	close(next)
	wg.Wait()
	r.Latency = summarize(took)
	*f.out = append(*f.out, r)
	fmt.Printf("run %d %-24s %-34s %v retry-after %v p50 %.1f p95 %.1f max %.1f ms\n", f.run, failure, phase, r.Answers, r.RetryAfter, r.Latency.P50, r.Latency.P95, r.Latency.Max)
}

func (f failureRun) request(i int, path, body string) (*http.Response, error) {
	t := f.g.tenants[i%len(f.g.tenants)]
	req, err := http.NewRequestWithContext(f.b.ctx, http.MethodPost, f.g.url+path, strings.NewReader(strings.ReplaceAll(body, "$DS", t.datasource)))
	if err != nil {
		return nil, err
	}
	for k, v := range map[string]string{"Authorization": "Bearer " + f.g.key, "QB-Tenant": t.name, "QB-Subject": "bench", "Content-Type": "application/json"} {
		req.Header.Set(k, v)
	}
	return f.g.client.Do(req)
}

func (f failureRun) ask(question string) func(int) (*http.Response, error) {
	return func(i int) (*http.Response, error) {
		return f.request(i, "/v1/queries/generate", `{"datasource_id":"$DS","question":"`+question+`"}`)
	}
}

func (f failureRun) check(i int) (*http.Response, error) {
	return f.request(i, "/v1/queries/validate", `{"datasource_id":"$DS","ir":`+benchIR+`}`)
}

func (f failureRun) provider(cooldown time.Duration) error {
	const name = "model provider outage"
	f.phase(name, "before", 20, 1, f.ask("orders"))
	f.phase(name, "first questions", 5, 1, f.ask("OUTAGE"))
	f.phase(name, "circuit open", 200, 8, f.ask("OUTAGE"))
	f.phase(name, "open: validate still works", 50, 4, f.check)
	time.Sleep(cooldown)
	f.phase(name, "still down after the cooldown", 20, 1, f.ask("OUTAGE"))
	time.Sleep(cooldown)
	f.phase(name, "provider is back", 20, 1, f.ask("orders"))
	return nil
}

func (f failureRun) database(args ...string) error {
	c := append(append([]string{}, f.b.compose[1:]...), args...)
	if out, err := exec.CommandContext(f.b.ctx, f.b.compose[0], c...).CombinedOutput(); err != nil {
		return fmt.Errorf("compose %v: %w: %s", args, err, out)
	}
	return nil
}

func (f failureRun) metadataDown() error {
	recovered := func(name string) error {
		start := time.Now()
		for time.Since(start) < time.Minute {
			if res, err := f.check(0); err == nil {
				_ = res.Body.Close()
				if res.StatusCode == http.StatusOK {
					f.phase(name, fmt.Sprintf("after (first 200 in %.0f ms)", ms(time.Since(start))), 50, 4, f.check)
					return nil
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
		return fmt.Errorf("%s: no recovery", name)
	}
	// Frozen: connections stay open and nothing answers.
	const frozen = "metadata store frozen"
	if err := f.database("pause", "fixture-db"); err != nil {
		return err
	}
	f.phase(frozen, "during", 16, 16, f.check)
	if err := f.database("unpause", "fixture-db"); err != nil {
		return err
	}
	if err := recovered(frozen); err != nil {
		return err
	}
	const stopped = "metadata store stopped"
	if err := f.database("stop", "fixture-db"); err != nil {
		return err
	}
	f.phase(stopped, "during", 50, 8, f.check)
	f.phase(stopped, "during: readiness", 5, 1, func(int) (*http.Response, error) { return f.g.client.Get(f.g.url + "/readyz") })
	if err := f.database("start", "fixture-db"); err != nil {
		return err
	}
	if err := recovered(stopped); err != nil {
		return err
	}
	f.b.admin.Reset()
	return nil
}

// poolExhausted locks a table that every request reads, so that each one
// holds its connection until its deadline.
func (f failureRun) poolExhausted() error {
	const name = "metadata pool exhausted"
	conn, err := pgx.Connect(f.b.ctx, f.b.admin.Config().ConnString())
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(f.b.ctx, `BEGIN; LOCK TABLE qb_meta.policies IN ACCESS EXCLUSIVE MODE`); err != nil {
		return err
	}
	f.phase(name, "during", 64, 64, f.check)
	if _, err := conn.Exec(f.b.ctx, `ROLLBACK`); err != nil {
		return err
	}
	f.phase(name, "right after", 64, 16, f.check)
	return nil
}

// slowClients opens connections that send their request a byte at a time and
// measures when the gateway closes them, and what others get meanwhile.
func (f failureRun) slowClients() error {
	const name, count = "slow clients", 200
	head := "POST /v1/queries/validate HTTP/1.1\r\nHost: bench\r\nContent-Type: application/json\r\nAuthorization: Bearer " + f.g.key +
		"\r\nQB-Tenant: " + f.g.tenants[0].name + "\r\nQB-Subject: bench\r\n"
	for _, kind := range []struct{ phase, send string }{
		{"200 connections, unfinished headers", head},
		{"200 connections, unfinished body", head + "Content-Length: 1000\r\n\r\n{"},
	} {
		var wg sync.WaitGroup
		var mu sync.Mutex
		var open []time.Duration
		answers := map[string]int{}
		for range count {
			wg.Go(func() {
				conn, err := net.Dial("tcp", f.g.addr)
				if err != nil {
					return
				}
				defer conn.Close()
				start := time.Now()
				_, _ = io.WriteString(conn, kind.send)
				_ = conn.SetReadDeadline(start.Add(time.Minute))
				go func() {
					for range 60 {
						time.Sleep(time.Second)
						if _, err := io.WriteString(conn, "x"); err != nil {
							return
						}
					}
				}()
				raw, _ := io.ReadAll(conn)
				status, _, _ := strings.Cut(strings.TrimPrefix(string(raw), "HTTP/1.1 "), "\r\n")
				if len(raw) == 0 {
					status = "closed"
				}
				mu.Lock()
				open = append(open, time.Since(start))
				answers[status]++
				mu.Unlock()
			})
		}
		time.Sleep(time.Second)
		f.phase(name, kind.phase+": other clients", 200, 8, f.check)
		wg.Wait()
		r := FailureResult{Run: f.run, Failure: name, Phase: kind.phase + ": time until closed", Answers: answers, Latency: summarize(open)}
		*f.out = append(*f.out, r)
		fmt.Printf("run %d %-24s %s %v p50 %.0f max %.0f ms\n", f.run, name, r.Phase, answers, r.Latency.P50, r.Latency.Max)
	}
	return nil
}
