// Command bench measures QueryBridge on this machine: vector search, the
// cost of what each request loads, the gateway under load, and how it fails.
// Run it with scripts/bench.sh, which starts and removes its own database.
//
// All data is synthetic and the model is scripted. Results are written as
// JSON with the machine, versions, load and sample sizes they were made with.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Environment describes where and when a result was made.
type Environment struct {
	Date      string `json:"date"`
	Commit    string `json:"commit"`
	CPU       string `json:"cpu"`
	CPUs      int    `json:"cpus"`
	MemoryKB  string `json:"memory_total"`
	Kernel    string `json:"kernel"`
	Go        string `json:"go"`
	Postgres  string `json:"postgres"`
	PGVector  string `json:"pgvector"`
	Settings  string `json:"postgres_settings"`
	LoadStart string `json:"loadavg_start"`
	LoadEnd   string `json:"loadavg_end"`
}

type report struct {
	Environment Environment `json:"environment"`
	Notes       []string    `json:"notes"`
	Results     any         `json:"results"`
}

type bench struct {
	ctx   context.Context
	admin *pgxpool.Pool // superuser on querybridge_meta
	meta  string        // DSN of the gateway's role
	out   string
	runs  int
	quick bool
	// gateway is the binary to load; db pauses and resumes the database.
	gateway string
	compose []string
}

func main() {
	adminDSN := flag.String("admin", "", "superuser DSN of querybridge_meta")
	metaDSN := flag.String("meta", "", "DSN of the gateway's role on querybridge_meta")
	out := flag.String("out", "docs/benchmarks/results", "directory for results")
	runs := flag.Int("runs", 3, "repetitions of every measurement")
	quick := flag.Bool("quick", false, "small sizes and short steps, to try the script; not for results")
	gateway := flag.String("gateway", "", "gateway binary")
	compose := flag.String("compose", "", "compose command, to pause the database")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	b := &bench{ctx: ctx, meta: *metaDSN, out: *out, runs: *runs, quick: *quick, gateway: *gateway, compose: strings.Fields(*compose)}
	if err := b.run(*adminDSN, flag.Args()); err != nil {
		fmt.Fprintln(os.Stderr, "bench:", err)
		os.Exit(1)
	}
}

func (b *bench) run(adminDSN string, names []string) error {
	var err error
	if b.admin, err = pgxpool.New(b.ctx, adminDSN); err != nil {
		return err
	}
	defer b.admin.Close()
	all := map[string]func() (any, []string, error){"cost": b.cost, "vectors": b.vectors, "pipeline": b.pipeline, "failures": b.failures}
	if len(names) == 0 {
		names = []string{"cost", "vectors", "pipeline", "failures"}
	}
	for _, name := range names {
		f := all[name]
		if f == nil {
			return fmt.Errorf("unknown benchmark %q", name)
		}
		fmt.Printf("\n### %s\n", name)
		env, err := b.environment()
		if err != nil {
			return err
		}
		results, notes, err := f()
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		env.LoadEnd = loadavg()
		raw, err := json.MarshalIndent(report{env, notes, results}, "", " ")
		if err != nil {
			return err
		}
		if err := os.MkdirAll(b.out, 0o755); err != nil {
			return err
		}
		path := filepath.Join(b.out, name+".json")
		if err := os.WriteFile(path, append(raw, '\n'), 0o644); err != nil {
			return err
		}
		fmt.Println("wrote", path)
	}
	return nil
}

func (b *bench) environment() (Environment, error) {
	e := Environment{Date: time.Now().UTC().Format(time.RFC3339), CPUs: runtime.NumCPU(), Go: runtime.Version(), LoadStart: loadavg()}
	if out, err := exec.Command("git", "rev-parse", "--short", "HEAD").Output(); err == nil {
		e.Commit = strings.TrimSpace(string(out))
	}
	if out, err := exec.Command("uname", "-sr").Output(); err == nil {
		e.Kernel = strings.TrimSpace(string(out))
	}
	e.CPU = procField("/proc/cpuinfo", "model name")
	e.MemoryKB = procField("/proc/meminfo", "MemTotal")
	err := b.admin.QueryRow(b.ctx, `SELECT current_setting('server_version'), (SELECT extversion FROM pg_extension WHERE extname = 'vector'),
	  (SELECT string_agg(name || '=' || current_setting(name), ' ' ORDER BY name) FROM pg_settings
	   WHERE name IN ('shared_buffers', 'work_mem', 'maintenance_work_mem', 'effective_cache_size', 'max_parallel_workers_per_gather', 'jit'))`).
		Scan(&e.Postgres, &e.PGVector, &e.Settings)
	return e, err
}

func loadavg() string {
	raw, _ := os.ReadFile("/proc/loadavg")
	f := strings.Fields(string(raw))
	return strings.Join(f[:min(3, len(f))], " ")
}

func procField(path, key string) string {
	raw, _ := os.ReadFile(path)
	for line := range strings.Lines(string(raw)) {
		if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == key {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// Latency summarizes durations in milliseconds.
type Latency struct {
	N    int     `json:"n"`
	Mean float64 `json:"mean_ms"`
	P50  float64 `json:"p50_ms"`
	P95  float64 `json:"p95_ms"`
	P99  float64 `json:"p99_ms"`
	Max  float64 `json:"max_ms"`
}

func summarize(d []time.Duration) Latency {
	if len(d) == 0 {
		return Latency{}
	}
	d = slices.Sorted(slices.Values(d))
	var sum time.Duration
	for _, x := range d {
		sum += x
	}
	// Nearest rank, so every value was really observed.
	at := func(p float64) float64 { return ms(d[max(int(math.Ceil(p*float64(len(d))))-1, 0)]) }
	return Latency{N: len(d), Mean: ms(sum / time.Duration(len(d))), P50: at(.5), P95: at(.95), P99: at(.99), Max: ms(d[len(d)-1])}
}

func ms(d time.Duration) float64 { return math.Round(float64(d.Microseconds())/10) / 100 }

func timed(n int, f func(i int) error) ([]time.Duration, error) {
	out := make([]time.Duration, 0, n)
	for i := range n {
		start := time.Now()
		if err := f(i); err != nil {
			return nil, err
		}
		out = append(out, time.Since(start))
	}
	return out, nil
}
