package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/saurabhraghuvanshii/querybridge/internal/auth"
	"github.com/saurabhraghuvanshii/querybridge/internal/config"
	"github.com/saurabhraghuvanshii/querybridge/internal/metastore"
)

// runMigrate applies pending metadata store migrations and prints a JSON
// summary. It is safe to run concurrently (advisory lock) and repeatedly.
func runMigrate(ctx context.Context, args []string, lookup config.Lookup, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("querybridge migrate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(lookup)
	if err != nil {
		return err
	}
	if cfg.MetadataDSN == "" {
		return fmt.Errorf("migrate: %s is required", config.EnvMetadataDSN)
	}
	store, err := metastore.Open(ctx, cfg.MetadataDSN)
	if err != nil {
		return err
	}
	defer store.Close()
	applied, err := store.Migrate(ctx)
	if err != nil {
		return err
	}
	if applied == nil {
		applied = []int{}
	}
	return json.NewEncoder(stdout).Encode(map[string]any{"applied": applied, "metadata_store": config.RedactDSN(cfg.MetadataDSN)})
}

type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

// runKeygen creates an API key. With -keys-file the hashed record is added to
// that file (created if absent) and only the token is printed; otherwise the
// token and the record are printed as JSON for the operator to store.
func runKeygen(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("querybridge keygen", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var tenants, scopes listFlag
	app := fs.String("app", "", "application id (required)")
	fs.Var(&tenants, "tenant", "tenant the key may act for (repeatable, required)")
	fs.Var(&scopes, "scope", "scope to grant (repeatable, required): datasources:read, datasources:write, query:generate, query:execute, schema:read, schema:write, policy:read, policy:write")
	expires := fs.Duration("expires", 0, "optional lifetime, e.g. 720h")
	description := fs.String("description", "", "optional description")
	keysFile := fs.String("keys-file", "", "add the key to this key file (created if absent)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("keygen: unexpected arguments %v", fs.Args())
	}
	if *expires < 0 {
		return errors.New("keygen: -expires must be positive")
	}

	k, err := auth.GenerateKey()
	if err != nil {
		return err
	}
	rec := auth.KeyRecord{ID: k.KeyID, ApplicationID: *app, SecretSHA256: k.SecretSHA256,
		Tenants: tenants, Description: *description}
	for _, s := range scopes {
		rec.Scopes = append(rec.Scopes, auth.Scope(s))
	}
	if *expires > 0 {
		t := time.Now().UTC().Add(*expires).Truncate(time.Second)
		rec.ExpiresAt = &t
	}
	if err := (auth.KeyFile{Version: auth.KeyFileVersion, Keys: []auth.KeyRecord{rec}}).Validate(); err != nil {
		return fmt.Errorf("keygen: %w", err)
	}

	if *keysFile != "" {
		kf := auth.KeyFile{Version: auth.KeyFileVersion}
		if _, err := os.Stat(*keysFile); err == nil {
			if kf, err = auth.LoadKeyFile(*keysFile); err != nil {
				return err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		kf.Keys = append(kf.Keys, rec)
		if err := auth.WriteKeyFile(*keysFile, kf); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stderr, "added key %s to %s; the token below is shown once and cannot be recovered\n", rec.ID, *keysFile)
		_, err := fmt.Fprintln(stdout, k.Token)
		return err
	}
	_, _ = fmt.Fprintln(stderr, "store api_key now: it is shown once and cannot be recovered; add key_record to the key file")
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(map[string]any{"api_key": k.Token, "key_record": rec})
}
