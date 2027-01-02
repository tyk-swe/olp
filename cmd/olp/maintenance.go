package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"time"
	"unicode/utf8"

	"github.com/tyk-swe/olp/internal/identity"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/console"
	"github.com/tyk-swe/olp/internal/platform/coordination"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/platform/signing"
	"github.com/tyk-swe/olp/internal/platform/staging"
	"github.com/tyk-swe/olp/internal/plugins/index"
	"github.com/tyk-swe/olp/internal/providers/catalog"
	providerconnection "github.com/tyk-swe/olp/internal/providers/connection"
)

type MaintenanceOptions struct {
	DryRun            bool
	SkipConsole       bool
	RetirementVersion int
	AccountEmail      string
	PasswordFile      string
	ResetMFA          bool
}

func readPasswordFile(path string) (string, error) {
	if path == "-" {
		return readPassword(os.Stdin)
	}
	if path == "" {
		tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
		if err != nil {
			return "", errors.New("provide a password file or use - for stdin when no terminal is available")
		}
		defer func() { _ = tty.Close() }()
		echo := func(mode string) error {
			cmd := exec.Command("stty", mode)
			cmd.Stdin = tty
			return cmd.Run()
		}
		if err := echo("-echo"); err != nil {
			return "", fmt.Errorf("cannot disable terminal echo: %w", err)
		}
		defer func() { _ = echo("echo") }()
		_, _ = fmt.Fprint(tty, "New password: ")
		defer func() { _, _ = fmt.Fprintln(tty) }()
		line, err := bufio.NewReaderSize(tty, 4098).ReadSlice('\n')
		if err != nil {
			return "", fmt.Errorf("cannot read password: %w", err)
		}
		return readPassword(bytes.NewReader(line))
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("password file must be a regular file")
	}
	if info.Mode().Perm()&0077 != 0 {
		return "", errors.New("password file must not grant group or other permissions")
	}
	file, err := os.Open(path)
	if err != nil {
		return "", errors.New("password file is unreadable")
	}
	defer func() { _ = file.Close() }()
	return readPassword(file)
}

func readPassword(input io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(input, 4098))
	if err != nil {
		return "", errors.New("password file is unreadable")
	}
	if len(data) > 4097 {
		return "", errors.New("password file exceeds the 4097 byte limit")
	}
	if before, ok := bytes.CutSuffix(data, []byte("\n")); ok {
		data = before
		data = bytes.TrimSuffix(data, []byte("\r"))
	}
	if !utf8.Valid(data) {
		return "", errors.New("password file is not valid UTF-8")
	}
	return string(data), nil
}

func maintenanceTimeout(c Config, command string) time.Duration {
	if command == "migrate" || command == "reencrypt" {
		return 30 * time.Minute
	}
	return c.Timeouts.Startup
}

func Maintenance(ctx context.Context, c Config, command string, options MaintenanceOptions, output io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, maintenanceTimeout(c, command))
	defer cancel()
	connection, err := database.Configuration(c.Database.URL, c.Database.MaxConnections, c.Timeouts.Request)
	if err != nil {
		return err
	}
	pool, err := database.Open(ctx, connection)
	if err != nil {
		return err
	}
	defer pool.Close()
	if command == "reset-password" {
		password, err := readPasswordFile(options.PasswordFile)
		if err != nil {
			return err
		}
		result, err := identity.RecoverPassword(ctx, pool, options.AccountEmail, password, options.ResetMFA)
		if err != nil {
			return err
		}
		return json.NewEncoder(output).Encode(result)
	}
	if command == "migrate" {
		if err = database.Migrate(ctx, pool); err != nil {
			return err
		}
		if c.Database.RuntimeRole != "" {
			role := pgx.Identifier{c.Database.RuntimeRole}.Sanitize()
			tx, err := pool.Begin(ctx)
			if err != nil {
				return errors.New("cannot grant runtime privileges")
			}
			defer func() { _ = tx.Rollback(ctx) }()
			for _, statement := range []string{"GRANT USAGE ON SCHEMA olp TO " + role, "GRANT SELECT,INSERT,UPDATE,DELETE ON ALL TABLES IN SCHEMA olp TO " + role, "GRANT USAGE,SELECT ON ALL SEQUENCES IN SCHEMA olp TO " + role, "REVOKE INSERT,UPDATE,DELETE ON olp.migrations FROM " + role} {
				if _, err = tx.Exec(ctx, statement); err != nil {
					return errors.New("cannot grant runtime privileges; the runtime role must already exist")
				}
			}
			if err = tx.Commit(ctx); err != nil {
				return errors.New("cannot commit runtime privileges")
			}
		}
		return json.NewEncoder(output).Encode(map[string]any{"migration": "complete"})
	}
	installation, err := database.Installation(ctx, pool)
	if err != nil {
		return err
	}
	auth, keys, err := loadSecrets(ctx, c, installation)
	if err != nil {
		return err
	}
	var fingerprint []byte
	var active *int
	if err = pool.QueryRow(ctx, "SELECT auth_fingerprint,active_key_version FROM olp.installation WHERE singleton").Scan(&fingerprint, &active); err != nil {
		return errors.New("cannot inspect installation key state")
	}
	if fingerprint != nil && !hmac.Equal(fingerprint, auth.Digest(secrets.InstallationDigest, "identity")) {
		return errors.New("authentication key does not match the installation")
	}
	rotated := 0
	if command == "reencrypt" && !options.DryRun {
		if active == nil {
			return errors.New("start the installation before rotating master keys")
		}
		rotated, err = keys.Rotate(ctx, pool, installation)
		if err != nil {
			return err
		}
	}
	versions, err := keys.VerifyAll(ctx, pool, installation)
	if err != nil {
		return err
	}
	if command == "verify-retirement" {
		if options.RetirementVersion == keys.Active || active == nil || *active != keys.Active || versions[options.RetirementVersion] != 0 {
			return errors.New("master-key version is active or still referenced; finish rotation before retirement")
		}
	}
	report := map[string]any{"ok": true, "installation_id": installation, "valkey_namespace": coordination.Namespace(installation), "active_version": keys.Active, "stored_versions": versions, "reencrypted": rotated, "dry_run": options.DryRun}
	if command == "doctor" {
		if err := inspectDoctor(ctx, c, options.SkipConsole, report); err != nil {
			return err
		}
	}
	return json.NewEncoder(output).Encode(report)
}

func inspectDoctor(ctx context.Context, c Config, skipConsole bool, report map[string]any) error {
	referenceCatalog, err := catalog.Embedded()
	if err != nil {
		return err
	}
	report["reference_catalog"] = map[string]any{"sha256": referenceCatalog.SHA256, "key_id": referenceCatalog.KeyID, "published_at": referenceCatalog.Catalog.PublishedAt, "channel": signing.Channel}
	pluginIndex, err := index.Embedded()
	if err != nil {
		return err
	}
	report["plugin_index"] = map[string]any{"sha256": pluginIndex.SHA256, "key_id": pluginIndex.KeyID, "published_at": pluginIndex.Index.PublishedAt}
	if c.Valkey.URL != "" {
		vc, err := coordination.Configuration(c.Valkey.URL, c.Valkey.CAFile, c.Timeouts.Request)
		if err != nil {
			return err
		}
		client, err := coordination.Open(ctx, vc)
		if err != nil {
			return err
		}
		defer client.Close()
		if err = client.Ping(ctx); err != nil {
			return err
		}
	}
	if !skipConsole {
		if _, err := os.Stat(filepath.Join(c.HTTP.ConsoleDir, "index.html")); err != nil {
			return errors.New("console index.html is unavailable")
		}
		_, closeAssets, err := console.Handler(c.HTTP.ConsoleDir)
		if err != nil {
			return err
		}
		if err := closeAssets(); err != nil {
			return err
		}
	}
	if c.Egress.ConnectorConfigFile != "" {
		policy := c.Egress.policy()
		if _, err = providerconnection.LoadMounted(c.Egress.ConnectorConfigFile, &policy); err != nil {
			return err
		}
	}
	spool, err := staging.NewSpool(c.Media.spoolDirectory(), c.Media.SpoolCapacityBytes, slog.New(slog.NewJSONHandler(io.Discard, nil)))
	if err != nil {
		return err
	}
	return spool.Close()
}
