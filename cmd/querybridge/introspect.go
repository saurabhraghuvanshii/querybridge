package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/config"
	"github.com/saurabhraghuvanshii/querybridge/internal/introspect"
	"github.com/saurabhraghuvanshii/querybridge/internal/schema"
)

// Environment variables read by `querybridge introspect`.
const (
	envIntrospectDSN = "QB_INTROSPECT_DSN"
	envAPIKey        = "QB_API_KEY"
)

// runIntrospect introspects a PostgreSQL database with the caller's own
// (read-only) credentials and prints or uploads the normalized snapshot.
// The DSN is taken from an environment variable or a file, never from a
// flag, so it does not appear in shell history or process listings.
func runIntrospect(ctx context.Context, args []string, lookup config.Lookup, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("querybridge introspect", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var schemas listFlag
	fs.Var(&schemas, "schema", "database schema to introspect (repeatable, required)")
	dsnEnv := fs.String("dsn-env", envIntrospectDSN, "environment variable holding the PostgreSQL DSN")
	dsnFile := fs.String("dsn-file", "", "file holding the PostgreSQL DSN (instead of -dsn-env)")
	out := fs.String("out", "", "write the snapshot to this file (mode 0600) instead of stdout")
	timeout := fs.Duration("timeout", 60*time.Second, "overall timeout")
	upload := fs.Bool("upload", false, "upload the snapshot to a gateway (API key from "+envAPIKey+")")
	gateway := fs.String("gateway", "", "gateway base URL for -upload, e.g. http://127.0.0.1:8080")
	dsID := fs.String("datasource", "", "datasource id for -upload")
	tenant := fs.String("tenant", "", "QB-Tenant for -upload")
	subject := fs.String("subject", "querybridge-cli", "QB-Subject for -upload")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("introspect: unexpected arguments %v", fs.Args())
	}
	opts := introspect.Options{Schemas: schemas}
	if err := introspect.ValidateOptions(&opts); err != nil {
		return fmt.Errorf("introspect: %w", err)
	}
	var apiKey string
	if *upload {
		apiKey, _ = lookup(envAPIKey)
		if apiKey == "" || *gateway == "" || *dsID == "" || *tenant == "" {
			return fmt.Errorf("introspect: -upload requires -gateway, -datasource, -tenant and %s", envAPIKey)
		}
		if err := checkGatewayURL(*gateway, stderr); err != nil {
			return err
		}
	}
	dsn, err := readDSN(lookup, *dsnEnv, *dsnFile)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	snap, err := introspect.Discover(ctx, dsn, opts)
	if err != nil {
		return err
	}
	for _, w := range snap.Warnings {
		_, _ = fmt.Fprintln(stderr, "warning:", w)
	}
	_, _ = fmt.Fprintf(stderr, "introspected %d resource(s), %d relationship(s); content_sha256 %s\n",
		len(snap.Resources), len(snap.Relationships), schema.ContentHash(snap))

	body, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	body = append(body, '\n')
	switch {
	case *upload:
		return uploadSnapshot(ctx, *gateway, *dsID, *tenant, *subject, apiKey, body, stdout)
	case *out != "":
		return os.WriteFile(*out, body, 0o600)
	default:
		_, err := stdout.Write(body)
		return err
	}
}

func readDSN(lookup config.Lookup, envName, file string) (string, error) {
	if file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("introspect: cannot read -dsn-file: %w", err)
		}
		if dsn := strings.TrimSpace(string(b)); dsn != "" && len(dsn) <= 4096 {
			return dsn, nil
		}
		return "", errors.New("introspect: -dsn-file is empty or too large")
	}
	if v, ok := lookup(envName); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v), nil
	}
	return "", fmt.Errorf("introspect: set %s (or use -dsn-env/-dsn-file) to a PostgreSQL DSN", envName)
}

// checkGatewayURL accepts http(s) URLs and warns when an API key would be
// sent in cleartext to a non-loopback host.
func checkGatewayURL(raw string, stderr io.Writer) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return errors.New("introspect: -gateway must be an http(s) URL without credentials")
	}
	if u.Scheme == "http" {
		if ip := net.ParseIP(u.Hostname()); u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
			_, _ = fmt.Fprintln(stderr, "warning: sending the API key over plain http to a non-loopback host")
		}
	}
	return nil
}

func uploadSnapshot(ctx context.Context, gateway, dsID, tenant, subject, apiKey string, body []byte, stdout io.Writer) error {
	endpoint := strings.TrimRight(gateway, "/") + "/v1/datasources/" + url.PathEscape(dsID) + "/schema/snapshots"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("QB-Tenant", tenant)
	req.Header.Set("QB-Subject", subject)
	req.Header.Set("QB-API-Version", "1")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("introspect: upload failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		var env struct {
			Error struct{ Code, Message string } `json:"error"`
		}
		_ = json.Unmarshal(respBody, &env)
		return fmt.Errorf("introspect: upload rejected: HTTP %d %s: %s", resp.StatusCode, env.Error.Code, env.Error.Message)
	}
	_, err = stdout.Write(respBody)
	return err
}
