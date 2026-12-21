package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"
)

// LoadResult is one step: a number of clients that each send the next
// request as soon as they have the answer to the last one.
type LoadResult struct {
	Run             int            `json:"run"`
	Endpoint        string         `json:"endpoint"`
	Limits          string         `json:"limits"`
	MetadataConns   int            `json:"metadata_max_conns"`
	Clients         int            `json:"clients"`
	Seconds         float64        `json:"seconds"`
	PerSecond       float64        `json:"answered_per_second"`
	Statuses        map[string]int `json:"statuses"`
	TransportErrors int            `json:"transport_errors"`
	Latency         Latency        `json:"latency_of_200"`
	Refused         Latency        `json:"latency_of_refusals"`
	RSS             float64        `json:"rss_mib"`
	PeakRSS         float64        `json:"peak_rss_mib"`
	CPUPercent      float64        `json:"cpu_percent_of_one_core"`
	Load            string         `json:"loadavg"`
}

// CancelResult shows that clients who give up do not keep their places.
type CancelResult struct {
	Run              int     `json:"run"`
	Started          int     `json:"started"`
	RefusedWhileFull int     `json:"refused_while_full"`
	OKAfterCancel    int     `json:"ok_after_cancel"`
	SentAfterCancel  int     `json:"sent_after_cancel"`
	FirstFree        float64 `json:"ms_until_all_places_were_free"`
}

// TokenResult holds what the scripted provider counted for one question.
type TokenResult struct {
	Calls        int   `json:"calls"`
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
}

type pipelineResults struct {
	ModelDelayMS int64          `json:"model_delay_ms"`
	Tenants      int            `json:"tenants"`
	Idle         float64        `json:"idle_rss_mib"`
	Load         []LoadResult   `json:"load"`
	Cancellation []CancelResult `json:"cancellation"`
	Tokens       TokenResult    `json:"scripted_tokens_per_question"`
}

func (b *bench) pipeline() (any, []string, error) {
	dir, err := os.MkdirTemp("", "qb-bench-")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(dir)
	pools, clients, length := []int{4, 8, 16}, []int{1, 16, 64, 256}, 5*time.Second
	if b.quick {
		pools, clients, length = []int{4}, []int{1, 16}, time.Second
	}
	res := pipelineResults{ModelDelayMS: modelDelay.Milliseconds(), Tenants: benchTenants}
	open := []string{"QB_GENERATION_CONCURRENCY=1000", "QB_GENERATION_TENANT_CONCURRENCY=1000"}
	for _, conns := range pools {
		g, err := b.startGateway(dir, modelDelay, append(open, "QB_METADATA_MAX_CONNS="+strconv.Itoa(conns))...)
		if err != nil {
			return nil, nil, err
		}
		if res.Idle == 0 {
			res.Idle, _, _ = g.usage()
			if res.Tokens, err = tokens(b.ctx, g); err != nil {
				g.stop()
				return nil, nil, err
			}
		}
		for run := 1; run <= b.runs; run++ {
			for _, endpoint := range []string{"validate", "generate"} {
				for _, n := range clients {
					r := load(b.ctx, g, endpoint, n, length)
					r.Run, r.Limits, r.MetadataConns = run, "off", conns
					res.Load = append(res.Load, r)
					printLoad(r)
				}
			}
		}
		g.stop()
	}
	// The same with the limits a gateway has when nothing is configured.
	g, err := b.startGateway(dir, modelDelay)
	if err != nil {
		return nil, nil, err
	}
	for run := 1; run <= b.runs; run++ {
		for _, n := range clients {
			r := load(b.ctx, g, "generate", n, length)
			r.Run, r.Limits = run, "default concurrency"
			res.Load = append(res.Load, r)
			printLoad(r)
		}
	}
	for run := 1; run <= b.runs; run++ {
		r, err := cancellation(b.ctx, g)
		if err != nil {
			g.stop()
			return nil, nil, err
		}
		r.Run = run
		res.Cancellation = append(res.Cancellation, r)
		fmt.Printf("run %d cancel: %+v\n", run, r)
	}
	g.stop()
	return res, []string{
		"closed loop: every client waits for its answer, then sends the next request at once. Clients share the machine with the gateway and the database",
		fmt.Sprintf("the model is scripted and answers after %d ms; with one call per question that is the floor of every generate latency", modelDelay.Milliseconds()),
		"rate limits are off in all steps; metadata_max_conns 0 means the gateway's default",
		"tokens are what the scripted provider counts (one for four bytes), not what a real model would count or cost",
	}, nil
}

func printLoad(r LoadResult) {
	fmt.Printf("run %d %-8s limits %-19s conns %2d clients %3d: %7.1f/s p50 %8.2f p95 %8.2f p99 %8.2f ms %v errors %d rss %.0f peak %.0f MiB cpu %.0f%%\n",
		r.Run, r.Endpoint, r.Limits, r.MetadataConns, r.Clients, r.PerSecond, r.Latency.P50, r.Latency.P95, r.Latency.P99, r.Statuses, r.TransportErrors, r.RSS, r.PeakRSS, r.CPUPercent)
}

func load(ctx context.Context, g *gateway, endpoint string, clients int, length time.Duration) LoadResult {
	g.resetPeak()
	_, _, cpuBefore := g.usage()
	var (
		mu          sync.Mutex
		ok, refused []time.Duration
		r           = LoadResult{Endpoint: endpoint, Clients: clients, Statuses: map[string]int{}}
		wg          sync.WaitGroup
	)
	start := time.Now()
	for c := range clients {
		wg.Go(func() {
			t := g.tenants[c%len(g.tenants)]
			for time.Since(start) < length && ctx.Err() == nil {
				var status int
				var err error
				sent := time.Now()
				if endpoint == "validate" {
					status, _, err = g.validate(ctx, t)
				} else {
					status, _, err = g.generate(ctx, t, "shipped orders")
				}
				took := time.Since(sent)
				mu.Lock()
				switch {
				case err != nil:
					r.TransportErrors++
				case status == http.StatusOK:
					ok = append(ok, took)
				default:
					refused = append(refused, took)
				}
				if err == nil {
					r.Statuses[strconv.Itoa(status)]++
				}
				mu.Unlock()
				if err == nil && status != http.StatusOK {
					time.Sleep(100 * time.Millisecond) // a client that backs off, though not as long as it is told
				}
			}
		})
	}
	wg.Wait()
	took := time.Since(start)
	rss, peak, cpu := g.usage()
	r.Seconds, r.PerSecond = math.Round(took.Seconds()*100)/100, math.Round(float64(len(ok))/took.Seconds()*10)/10
	r.Latency, r.Refused = summarize(ok), summarize(refused)
	r.RSS, r.PeakRSS, r.CPUPercent, r.Load = rss, peak, math.Round((cpu-cpuBefore).Seconds()/took.Seconds()*100), loadavg()
	return r
}

func tokens(ctx context.Context, g *gateway) (TokenResult, error) {
	status, raw, err := g.generate(ctx, g.tenants[0], "shipped orders")
	if err != nil {
		return TokenResult{}, err
	}
	if status != http.StatusOK {
		return TokenResult{}, fmt.Errorf("generate: %d %s", status, raw)
	}
	// The answer does not say; the gateway logs it.
	log, err := os.ReadFile(g.log)
	if err != nil {
		return TokenResult{}, err
	}
	var last TokenResult
	for line := range bytes.Lines(log) {
		var l struct {
			Message string `json:"msg"`
			TokenResult
		}
		if json.Unmarshal(line, &l) == nil && l.Message == "generation finished" {
			last = l.TokenResult
		}
	}
	if last.InputTokens == 0 {
		return last, errors.New("no token counts in the gateway's log")
	}
	return last, nil
}

// cancellation fills all places with slow questions, checks that one more is
// refused, gives them all up, and measures how soon the places are free.
func cancellation(ctx context.Context, g *gateway) (CancelResult, error) {
	const places = 32 // the default of QB_GENERATION_CONCURRENCY
	r := CancelResult{Started: places, SentAfterCancel: places}
	slow, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	for i := range places {
		wg.Go(func() { _, _, _ = g.generate(slow, g.tenants[i%len(g.tenants)], "SLOW") })
	}
	time.Sleep(time.Second)
	for i := range 10 {
		status, _, err := g.generate(ctx, g.tenants[i], "shipped orders")
		if err != nil {
			cancel()
			return r, err
		}
		if status == http.StatusServiceUnavailable {
			r.RefusedWhileFull++
		}
	}
	cancel()
	start := time.Now()
	wg.Wait()
	// All places are free when as many questions are answered at once.
	for time.Since(start) < 10*time.Second {
		var mu sync.Mutex
		ok := 0
		sent := time.Now()
		for i := range places {
			wg.Go(func() {
				if status, _, err := g.generate(ctx, g.tenants[i%len(g.tenants)], "shipped orders"); err == nil && status == http.StatusOK {
					mu.Lock()
					ok++
					mu.Unlock()
				}
			})
		}
		wg.Wait()
		if r.OKAfterCancel = ok; ok == places {
			r.FirstFree = ms(sent.Sub(start))
			return r, nil
		}
	}
	return r, nil
}
