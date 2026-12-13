package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/tyk-swe/olp/internal/cli"
	"github.com/tyk-swe/olp/internal/platform/telemetry"
)

const cliUsage = "usage: olp <all|gateway|control|worker|migrate|doctor|health-probe> [flags]\n" +
	"       olp init-secrets --dir DIR --database-dir DIR\n" +
	"       olp setup-token\n" +
	"       olp master-key <status|reencrypt|verify-retirement> [flags]\n" +
	"       olp account reset-password EMAIL PASSWORD_FILE [--reset-mfa] [flags]\n" +
	"       olp <GROUP|api> COMMAND [options]  (e.g. keys, routes, providers, usage, guardrails, config; run 'olp api help')\n" +
	"       olp guardrails run-fixtures --file FIXTURES --baseline-revision ID --candidate-revision ID [--output REPORT]\n" +
	"       olp client-env CLIENT --url ORIGIN --key-file FILE [--model ROUTE] [--format FORMAT] [--surface SURFACE]\n" +
	"       olp code-setup <preview|apply|status|detach> [options]\n" +
	"       olp version"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if code := runCLI(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr); code != 0 {
		os.Exit(code)
	}
}

func runCLI(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if err := runWithIO(ctx, args, getenv, stdout, stderr); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		if !cli.WriteJSONError(stderr, err) {
			_, _ = fmt.Fprintln(stderr, "olp:", err)
		}
		return 1
	}
	return 0
}

func run(ctx context.Context, args []string) error {
	return runWithIO(ctx, args, os.Getenv, os.Stdout, os.Stderr)
}

func runWithIO(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New(cliUsage)
	}
	command, options := args[0], args[1:]
	if cli.Handles(command) {
		return (cli.Runner{Getenv: getenv, Out: stdout, Err: stderr}).Run(ctx, args)
	}
	switch command {
	case "version", "--version":
		_, err := fmt.Fprintf(stdout, "olp %s\n", Version)
		return err
	case "help", "--help", "-h":
		_, err := fmt.Fprintln(stdout, cliUsage)
		return err
	case "account":
		return runAccountRecovery(ctx, options)
	case "migrate", "doctor":
		return runMaintenanceCommand(ctx, command, options, MaintenanceOptions{})
	case "master-key":
		return runMasterKey(ctx, options)
	case "init-secrets":
		return initSecrets(options, stdout)
	case "setup-token":
		if len(options) != 0 {
			return errors.New("setup-token takes no arguments")
		}
		return setupToken(getenv, stdout)
	case "health-probe":
		if len(options) != 0 {
			return errors.New("health-probe takes no arguments")
		}
		return healthProbe(ctx)
	case "internal-pre-stop":
		return preStop(ctx, options)
	}
	c, err := Parse(args, getenv, stderr)
	if err != nil {
		return err
	}
	log := slog.New(telemetry.LogHandler(slog.NewJSONHandler(stderr, &slog.HandlerOptions{Level: c.Telemetry.LogLevel})))
	return Run(ctx, c, log)
}

func runAccountRecovery(ctx context.Context, options []string) error {
	if len(options) < 3 || options[0] != "reset-password" || strings.HasPrefix(options[1], "-") || strings.HasPrefix(options[2], "-") {
		return errors.New("usage: olp account reset-password EMAIL PASSWORD_FILE [--reset-mfa] [flags]")
	}
	flags, reset := resetMFA(options[3:])
	maintenance := MaintenanceOptions{AccountEmail: options[1], PasswordFile: options[2], ResetMFA: reset}
	return runMaintenanceCommand(ctx, "reset-password", flags, maintenance)
}

func runMasterKey(ctx context.Context, options []string) error {
	const usage = "usage: olp master-key <status|reencrypt|verify-retirement> [flags]"
	if len(options) == 0 {
		return errors.New(usage)
	}
	command, flags := options[0], options[1:]
	switch command {
	case "status", "reencrypt":
		return runMaintenanceCommand(ctx, command, flags, MaintenanceOptions{})
	case "verify-retirement":
		if len(flags) == 0 {
			return errors.New("usage: olp master-key verify-retirement VERSION [flags]")
		}
		version, err := strconv.Atoi(flags[0])
		if err != nil || version < 1 {
			return errors.New("retirement version must be a positive integer")
		}
		return runMaintenanceCommand(ctx, command, flags[1:], MaintenanceOptions{RetirementVersion: version})
	default:
		return errors.New(usage)
	}
}

func runMaintenanceCommand(ctx context.Context, command string, args []string, options MaintenanceOptions) error {
	maintenance := options
	c, err := parseWithFlags(append([]string{"all"}, args...), os.Getenv, os.Stderr, func(f *flag.FlagSet) {
		switch command {
		case "doctor":
			f.BoolVar(&maintenance.SkipConsole, "skip-console", false, "skip static console asset verification")
		case "reencrypt":
			f.BoolVar(&maintenance.DryRun, "dry-run", false, "authenticate records without changing them")
		}
	})
	if err != nil {
		return err
	}
	return Maintenance(ctx, c, command, maintenance, os.Stdout)
}

func preStop(ctx context.Context, options []string) error {
	f := flag.NewFlagSet("internal-pre-stop", flag.ContinueOnError)
	seconds := f.Uint("seconds", 10, "pre-stop delay")
	if err := f.Parse(options); err != nil {
		return err
	}
	if f.NArg() != 0 || *seconds > 3600 {
		return errors.New("invalid pre-stop delay")
	}
	timer := time.NewTimer(time.Duration(*seconds) * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// resetMFA removes the recovery's --reset-mfa option from among the
// configuration flags that may surround it, up to a "--" terminator.
func resetMFA(options []string) ([]string, bool) {
	kept := make([]string, 0, len(options))
	reset := false
	for i, option := range options {
		if option == "--" {
			kept = append(kept, options[i:]...)
			break
		}
		if option == "--reset-mfa" || option == "-reset-mfa" {
			reset = true
			continue
		}
		kept = append(kept, option)
	}
	return kept, reset
}

func healthProbe(ctx context.Context) error {
	return healthProbeWithEnv(ctx, os.Getenv)
}

func healthProbeWithEnv(ctx context.Context, getenv func(string) string) error {
	address := getenv("OLP_OBSERVABILITY_LISTEN_ADDR")
	if address == "" {
		address = "127.0.0.1:9090"
	}
	parsed, err := netip.ParseAddrPort(address)
	if err != nil {
		return errors.New("invalid OLP_OBSERVABILITY_LISTEN_ADDR")
	}
	if parsed.Addr().IsUnspecified() {
		loopback := netip.MustParseAddr("127.0.0.1")
		if parsed.Addr().Is6() {
			loopback = netip.IPv6Loopback()
		}
		parsed = netip.AddrPortFrom(loopback, parsed.Port())
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+parsed.String()+"/health/ready", nil)
	if err != nil {
		return err
	}
	transport := &http.Transport{DialContext: (&net.Dialer{}).DialContext}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("readiness probe failed")
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return readinessProbeError(resp.StatusCode, body)
	}
	return nil
}

func readinessProbeError(status int, body []byte) error {
	const prefix = "https://openllmproxy.dev/problems/"
	var doc struct {
		Type   string `json:"type"`
		Detail string `json:"detail"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return fmt.Errorf("readiness probe returned %d", status)
	}
	code, ok := strings.CutPrefix(doc.Type, prefix)
	if !ok || !safeProbeText(code, 100) {
		return fmt.Errorf("readiness probe returned %d", status)
	}
	if safeProbeText(doc.Detail, 200) {
		return fmt.Errorf("readiness probe returned %d (%s): %s", status, code, doc.Detail)
	}
	return fmt.Errorf("readiness probe returned %d (%s)", status, code)
}

func safeProbeText(value string, maxLen int) bool {
	if value == "" || len(value) > maxLen {
		return false
	}
	return !strings.ContainsFunc(value, unicode.IsControl)
}
