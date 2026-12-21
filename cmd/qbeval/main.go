// Command qbeval evaluates QueryBridge (docs/evaluation.md).
//
// Usage:
//
//	qbeval offline [-check|-update] [-out F]  # needs neither a model nor a database
//	qbeval database [-out F]                  # needs the fixture database in QB_EVAL_DSN
//	qbeval live ...                           # asks a model; costs money, off unless approved
//	qbeval report [-out F]                    # writes the Markdown report from the results
//	qbeval snapshot                           # rewrites schema.json from the fixture database
//
// It runs SQL written by a model, so it must never be part of the gateway,
// and it only connects to the disposable fixture.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/eval"
	"github.com/saurabhraghuvanshii/querybridge/internal/intent"
	"github.com/saurabhraghuvanshii/querybridge/internal/llm"
	"github.com/saurabhraghuvanshii/querybridge/internal/llm/claude"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.LookupEnv, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "qbeval:", err)
		os.Exit(1)
	}
}

const dsnEnv = "QB_EVAL_DSN"

type lookup func(string) (string, bool)

func run(ctx context.Context, args []string, env lookup, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("needs a command: offline, database, live, report or snapshot")
	}
	fs := flag.NewFlagSet("qbeval "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", "eval", "directory with dataset/, baseline.json and results/")
	switch args[0] {
	case "offline":
		return runOffline(ctx, fs, dir, args[1:], stdout)
	case "database":
		return runDatabase(ctx, fs, dir, args[1:], env, stdout)
	case "live":
		return runLive(ctx, fs, dir, args[1:], env, stdout, stderr)
	case "report":
		return runReport(fs, dir, args[1:], stdout)
	case "snapshot":
		return runSnapshot(ctx, fs, dir, args[1:], env)
	}
	return fmt.Errorf("unknown command %q", args[0])
}

func load(ctx context.Context, dir string) (*eval.Env, error) {
	d, err := eval.Load(filepath.Join(dir, "dataset"))
	if err != nil {
		return nil, err
	}
	return eval.NewEnv(ctx, d)
}

func environment(ctx context.Context, e *eval.Env) eval.Environment {
	out := eval.Environment{DatasetSHA256: e.Data.SHA256, Time: time.Now().UTC().Truncate(time.Second),
		Commit: commit(ctx), Go: runtime.Version(), Platform: runtime.GOOS + "/" + runtime.GOARCH, CPUs: runtime.NumCPU(),
		IRPrompt: intent.PromptVersion, SQLPrompt: eval.SQLPromptVersion}
	if raw, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		for line := range strings.Lines(string(raw)) {
			if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == "model name" {
				out.CPU = strings.TrimSpace(v)
				break
			}
		}
	}
	return out
}

// commit names the code that is measured, and says when it has changes that
// are not committed. Results do not count as changes.
func commit(ctx context.Context) string {
	id, err := exec.CommandContext(ctx, "git", "rev-parse", "HEAD").Output()
	if err != nil {
		return "unknown"
	}
	out := strings.TrimSpace(string(id))
	if st, err := exec.CommandContext(ctx, "git", "status", "--porcelain", "--", ".", ":!eval/results", ":!*.md").Output(); err != nil || len(st) > 0 {
		out += " with uncommitted changes"
	}
	return out
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func readJSON(path string, v any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func failed(w io.Writer, title string, lines []string) error {
	if len(lines) == 0 {
		return nil
	}
	_, _ = fmt.Fprintf(w, "%s:\n  %s\n", title, strings.Join(lines, "\n  "))
	return fmt.Errorf("%w: %d %s", eval.ErrFailures, len(lines), title)
}

func runOffline(ctx context.Context, fs *flag.FlagSet, dir *string, args []string, stdout io.Writer) error {
	check := fs.Bool("check", false, "fail when a metric is worse than eval/baseline.json")
	update := fs.Bool("update", false, "accept the measured metrics as the new baseline")
	out := fs.String("out", "", "write the results as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	path := filepath.Join(*dir, "baseline.json")
	var b eval.Baseline
	if *check {
		if err := readJSON(path, &b); err != nil {
			return err
		}
	}
	e, err := load(ctx, *dir)
	if err != nil {
		return err
	}
	o, err := eval.MeasureOffline(ctx, e)
	if err != nil {
		return err
	}
	if *out != "" {
		if err := writeJSON(*out, eval.OfflineResults{Environment: environment(ctx, e), Offline: *o}); err != nil {
			return err
		}
	}
	if err := failed(stdout, "failures", o.Failures); err != nil {
		return err
	}
	if *update {
		return writeJSON(path, eval.Baseline{DatasetSHA256: e.Data.SHA256, Metrics: o.Metrics})
	}
	if *check {
		worse, better := b.Compare(e.Data.SHA256, o.Metrics)
		if len(better) > 0 {
			_, _ = fmt.Fprintf(stdout, "better than the baseline (qbeval offline -update keeps it):\n  %s\n", strings.Join(better, "\n  "))
		}
		if err := failed(stdout, "regressions", worse); err != nil {
			return err
		}
	}
	_, _ = fmt.Fprintf(stdout, "offline evaluation: %d questions (%d intents), %d metrics, no failures\n", len(e.Data.Cases), len(e.Data.Intents), len(o.Metrics))
	return nil
}

func open(ctx context.Context, env lookup, e *eval.Env) (*eval.Database, error) {
	dsn, ok := env(dsnEnv)
	if !ok {
		return nil, fmt.Errorf("%s is not set; scripts/eval.sh starts the fixture database and sets it", dsnEnv)
	}
	return eval.Open(ctx, dsn, e.Data.Snapshot.Source.Schemas)
}

func runDatabase(ctx context.Context, fs *flag.FlagSet, dir *string, args []string, env lookup, stdout io.Writer) error {
	out := fs.String("out", "", "write the results as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	e, err := load(ctx, *dir)
	if err != nil {
		return err
	}
	db, err := open(ctx, env, e)
	if err != nil {
		return err
	}
	defer db.Close()
	o, err := eval.MeasureOnDatabase(ctx, e, db)
	if err != nil {
		return err
	}
	if *out != "" {
		if err := writeJSON(*out, eval.DatabaseResults{Environment: environment(ctx, e), OnDatabase: *o}); err != nil {
			return err
		}
	}
	if err := failed(stdout, "failures", o.Failures); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "database evaluation: %d gold queries equal their SQL, %d wrong answers handled as expected\n", o.Metrics[0].N, len(o.WrongAnswers))
	return nil
}

func runSnapshot(ctx context.Context, fs *flag.FlagSet, dir *string, args []string, env lookup) error {
	if err := fs.Parse(args); err != nil {
		return err
	}
	e, err := load(ctx, *dir)
	if err != nil {
		return err
	}
	db, err := open(ctx, env, e)
	if err != nil {
		return err
	}
	defer db.Close()
	s, err := db.Snapshot(ctx, e.Data.Snapshot.Source.Schemas)
	if err != nil {
		return err
	}
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	// One table or relationship per line, for readable diffs.
	text := strings.ReplaceAll(string(b), `{"id":`, "\n"+`{"id":`) + "\n"
	return os.WriteFile(filepath.Join(*dir, "dataset", "schema.json"), []byte(text), 0o644)
}

func runReport(fs *flag.FlagSet, dir *string, args []string, stdout io.Writer) error {
	out := fs.String("out", "", "write the report here instead of to standard output")
	journal := fs.String("journal", "", "journal of a live run; without it the model metrics are NOT RUN")
	if err := fs.Parse(args); err != nil {
		return err
	}
	d, err := eval.Load(filepath.Join(*dir, "dataset"))
	if err != nil {
		return err
	}
	var off eval.OfflineResults
	var on eval.DatabaseResults
	if err := readJSON(filepath.Join(*dir, "results", "offline.json"), &off); err != nil {
		return err
	}
	if err := readJSON(filepath.Join(*dir, "results", "database.json"), &on); err != nil {
		return err
	}
	var model *eval.ModelResults
	if *journal != "" {
		j, err := eval.ReadJournal(*journal)
		if err != nil {
			return err
		}
		if model, err = eval.Summarize(d, j); err != nil {
			return err
		}
		if err := eval.WriteModelResults(filepath.Join(*dir, "results"), model); err != nil {
			return err
		}
	}
	text, err := eval.Report(d, off, on, model)
	if err != nil {
		return err
	}
	if *out == "" {
		_, err = io.WriteString(stdout, text)
		return err
	}
	return os.WriteFile(*out, []byte(text), 0o644)
}

func runLive(ctx context.Context, fs *flag.FlagSet, dir *string, args []string, env lookup, stdout, stderr io.Writer) error {
	approve := fs.Bool("i-approve-paid-calls", false, "make the calls; without it only the estimate is printed")
	provider := fs.String("provider", claude.ProviderName, "anthropic, or fake with -script to try the harness")
	script := fs.String("script", "", "rules of the fake provider")
	model := fs.String("model", claude.DefaultModel, "model ID")
	effort := fs.String("effort", "medium", "effort level")
	maxTokens := fs.Int("max-tokens-per-call", intent.DefaultMaxTokens, "output limit of one call, thinking included")
	journal := fs.String("journal", "", "file for the answers and the spending (required)")
	resume := fs.Bool("resume", false, "continue the run in -journal")
	split := fs.String("split", "all", "dev, heldout or all")
	limit := fs.Int("limit", 0, "ask only this many questions, drawn at random; 0 is all")
	seed := fs.Uint64("seed", 17, "order of the questions")
	archs := fs.String("architectures", "", "comma-separated; default is all five")
	var b eval.Budget
	fs.IntVar(&b.MaxCalls, "max-calls", 0, "most calls, over all sessions (required)")
	fs.Int64Var(&b.MaxTokens, "max-tokens", 0, "most tokens, input and output (required)")
	fs.Float64Var(&b.MaxCost, "max-cost", 0, "most money (required)")
	fs.StringVar(&b.Currency, "currency", "USD", "currency of -max-cost and the prices")
	fs.Float64Var(&b.Price.Input, "price-input", 0, "per million tokens (required)")
	fs.Float64Var(&b.Price.Output, "price-output", 0, "per million tokens (required)")
	fs.Float64Var(&b.Price.CacheRead, "price-cache-read", 0, "per million tokens (required)")
	fs.Float64Var(&b.Price.CacheWrite, "price-cache-write", 0, "per million tokens (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	e, err := load(ctx, *dir)
	if err != nil {
		return err
	}
	h := eval.Header{Provider: *provider, Model: *model, Effort: *effort, MaxTokens: *maxTokens, Architectures: eval.Architectures,
		Split: *split, Limit: *limit, Seed: *seed, DatasetSHA256: e.Data.SHA256, IRPrompt: intent.PromptVersion,
		SQLPrompt: eval.SQLPromptVersion, Commit: commit(ctx), Budget: b}
	if *archs != "" {
		h.Architectures = nil
		for a := range strings.SplitSeq(*archs, ",") {
			h.Architectures = append(h.Architectures, eval.Architecture(a))
		}
	}
	var p llm.Provider
	if *provider == llm.FakeProviderName {
		if p, err = llm.LoadScript(*script); err != nil {
			return err
		}
		h.Model, h.Effort = p.Model(), ""
	}
	est, err := e.Estimate(ctx, h)
	if err != nil {
		return err
	}
	_, _ = io.WriteString(stdout, est.String())

	switch *provider {
	case claude.ProviderName:
		if !*approve {
			_, _ = fmt.Fprintln(stdout, "Nothing was sent. Add -i-approve-paid-calls to make the calls.")
			return nil
		}
		// With another endpoint, whatever answers would be reported as the model.
		if v, _ := env("ANTHROPIC_BASE_URL"); v != "" {
			return errors.New("ANTHROPIC_BASE_URL is set; results would not be those of the named model")
		}
		p = claude.New(claude.Config{Model: *model, MaxTokens: *maxTokens, Effort: *effort})
	case llm.FakeProviderName:
	default:
		return fmt.Errorf("unknown provider %q", *provider)
	}
	if *journal == "" {
		return errors.New("-journal is required")
	}
	db, err := open(ctx, env, e)
	if err != nil {
		return err
	}
	defer db.Close()
	err = eval.RunLive(ctx, e, db, p, *journal, h, *resume, stderr)
	if errors.Is(err, eval.ErrBudget) {
		return fmt.Errorf("%w; the answers so far are in %s, raise the limits and add -resume to go on", err, *journal)
	}
	return err
}
