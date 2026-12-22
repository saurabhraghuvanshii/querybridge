// Command querybridge-mcp offers a QueryBridge gateway to an MCP client over
// stdin and stdout. The client starts it; docs/mcp.md shows how.
//
// It is configured by environment variables only and has one flag, -version.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/saurabhraghuvanshii/querybridge/internal/buildinfo"
	"github.com/saurabhraghuvanshii/querybridge/internal/config"
	"github.com/saurabhraghuvanshii/querybridge/internal/mcpserver"
)

const startTimeout = 15 * time.Second

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.LookupEnv, os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "querybridge-mcp:", err)
		os.Exit(1)
	}
}

// run serves until the client closes in or ctx ends. Nothing but protocol
// messages may be written to out.
func run(ctx context.Context, args []string, lookup config.Lookup, in io.ReadCloser, out io.WriteCloser, stderr io.Writer) error {
	fs := flag.NewFlagSet("querybridge-mcp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	version := fs.Bool("version", false, "print version and exit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return errors.New("no arguments are expected; settings are environment variables")
	}
	if *version {
		_, err := fmt.Fprintf(out, "querybridge-mcp %s (%s)\n", buildinfo.Version, buildinfo.Commit)
		return err
	}
	c, err := load(lookup)
	if err != nil {
		return err
	}
	start, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	s, err := mcpserver.New(start, c)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stderr, "querybridge-mcp %s: ready for tenant %s, rows %t\n", buildinfo.Version, c.Tenant, c.ReturnRows)
	if err := s.Run(ctx, &mcp.IOTransport{Reader: in, Writer: out}); err != nil && ctx.Err() == nil {
		return err
	}
	return nil
}

func load(lookup config.Lookup) (c mcpserver.Config, err error) {
	get := func(name string) string {
		v, _ := lookup(name)
		return strings.TrimSpace(v)
	}
	var errs []error
	on := func(name string) bool {
		v := get(name)
		if v == "" {
			return false
		}
		b, err := strconv.ParseBool(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s must be true or false", name))
		}
		return b
	}
	c = mcpserver.Config{GatewayURL: get("QB_MCP_GATEWAY_URL"), Tenant: get("QB_MCP_TENANT"), Subject: get("QB_MCP_SUBJECT"),
		ReturnRows: on("QB_MCP_RETURN_ROWS"), ReturnQuery: on("QB_MCP_RETURN_QUERY"), APIKey: get("QB_API_KEY")}
	if c.GatewayURL == "" {
		c.GatewayURL = "http://127.0.0.1:8080"
	}
	for r := range strings.SplitSeq(get("QB_MCP_ROLES"), ",") {
		if r = strings.TrimSpace(r); r != "" {
			c.Roles = append(c.Roles, r)
		}
	}
	if v := get("QB_MCP_TIMEOUT"); v != "" {
		if c.Timeout, err = time.ParseDuration(v); err != nil || c.Timeout <= 0 {
			errs = append(errs, errors.New("QB_MCP_TIMEOUT must be a positive duration such as 60s"))
		}
	}
	if file := get("QB_API_KEY_FILE"); file != "" {
		b, err := os.ReadFile(file)
		switch {
		case c.APIKey != "":
			errs = append(errs, errors.New("set QB_API_KEY or QB_API_KEY_FILE, not both"))
		case err != nil:
			errs = append(errs, errors.New("QB_API_KEY_FILE cannot be read"))
		}
		c.APIKey = strings.TrimSpace(string(b))
	}
	for name, v := range map[string]string{"QB_API_KEY or QB_API_KEY_FILE": c.APIKey, "QB_MCP_TENANT": c.Tenant, "QB_MCP_SUBJECT": c.Subject} {
		if v == "" {
			errs = append(errs, fmt.Errorf("%s is required", name))
		}
	}
	return c, errors.Join(errs...)
}
