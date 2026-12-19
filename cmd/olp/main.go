package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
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
	"       olp plugin-docker-proxy\n" +
	"       olp init-secrets --dir DIR [--database-dir DIR]\n" +
	"       olp setup-token [flags]\n" +
	"       olp master-key <status|reencrypt|verify-retirement> [flags]\n" +
	"       olp account reset-password EMAIL [PASSWORD_FILE] [--reset-mfa] [flags]\n" +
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
	runner := cli.Runner{Getenv: getenv, Out: stdout, Err: stderr}
	if cli.Handles(command) {
		return runner.Run(ctx, args)
	}
	switch command {
	case "version", "--version":
		_, err := fmt.Fprintf(stdout, "olp %s\n", Version)
		return err
	case "help", "--help", "-h":
		_, err := fmt.Fprintln(stdout, cliUsage)
		return err
	case "account":
		return runAccountRecovery(ctx, runner, options)
	case "migrate", "doctor":
		return runMaintenanceCommand(ctx, runner, command, options, MaintenanceOptions{})
	case "master-key":
		return runMasterKey(ctx, runner, options)
	case "plugin-docker-proxy":
		if len(options) != 0 {
			return errors.New("plugin-docker-proxy takes no arguments")
		}
		return runDockerProxy(ctx, getenv)
	case "init-secrets":
		return initSecrets(options, stdout)
	case "setup-token", "health-probe":
		f := flag.NewFlagSet(command, flag.ContinueOnError)
		f.SetOutput(stderr)
		var live bool
		if command == "setup-token" {
			f.String("public-origin", "", "public console origin")
			f.String("bootstrap-token-file", "", "bootstrap token file")
			f.String("bootstrap-token", "", "first-owner token")
		} else {
			f.String("observability-listen-addr", "", "health listener address")
			f.BoolVar(&live, "live", false, "check process liveness instead of gateway readiness")
		}
		if err := f.Parse(options); err != nil {
			return err
		}
		if f.NArg() != 0 {
			return fmt.Errorf("%s takes no arguments", command)
		}
		lookup := func(name string) string {
			key := strings.ToLower(strings.ReplaceAll(strings.TrimPrefix(name, "OLP_"), "_", "-"))
			if v := f.Lookup(key); v != nil && v.Value.String() != "" {
				return v.Value.String()
			}
			return getenv(name)
		}
		if command == "setup-token" {
			return setupToken(lookup, stdout)
		}
		return healthProbeWithEnv(ctx, lookup, live)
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

func runAccountRecovery(ctx context.Context, runner cli.Runner, options []string) error {
	if len(options) < 2 || options[0] != "reset-password" || strings.HasPrefix(options[1], "-") {
		return errors.New("usage: olp account reset-password EMAIL [PASSWORD_FILE] [--reset-mfa] [flags]")
	}
	path, remaining := "", options[2:]
	if len(remaining) > 0 && (remaining[0] == "-" || !strings.HasPrefix(remaining[0], "-")) {
		path, remaining = remaining[0], remaining[1:]
	}
	maintenance := MaintenanceOptions{AccountEmail: options[1], PasswordFile: path}
	return runMaintenanceCommand(ctx, runner, "reset-password", remaining, maintenance)
}

func runMasterKey(ctx context.Context, runner cli.Runner, options []string) error {
	const usage = "usage: olp master-key <status|reencrypt|verify-retirement> [flags]"
	if len(options) == 0 {
		return errors.New(usage)
	}
	command, flags := options[0], options[1:]
	switch command {
	case "status", "reencrypt":
		return runMaintenanceCommand(ctx, runner, command, flags, MaintenanceOptions{})
	case "verify-retirement":
		if len(flags) == 0 {
			return errors.New("usage: olp master-key verify-retirement VERSION [flags]")
		}
		version, err := strconv.Atoi(flags[0])
		if err != nil || version < 1 {
			return errors.New("retirement version must be a positive integer")
		}
		return runMaintenanceCommand(ctx, runner, command, flags[1:], MaintenanceOptions{RetirementVersion: version})
	default:
		return errors.New(usage)
	}
}

func maintenanceInvocation(command string) string {
	switch command {
	case "status", "reencrypt", "verify-retirement":
		return "olp master-key " + command
	case "reset-password":
		return "olp account reset-password"
	default:
		return "olp " + command
	}
}

func runMaintenanceCommand(ctx context.Context, runner cli.Runner, command string, args []string, options MaintenanceOptions) error {
	maintenance := options
	c, err := parseWithFlags(append([]string{"all"}, args...), runner.Getenv, runner.Err, func(f *flag.FlagSet) {
		f.Init(maintenanceInvocation(command), flag.ContinueOnError)
		switch command {
		case "doctor":
			f.BoolVar(&maintenance.SkipConsole, "skip-console", false, "skip static console asset verification")
		case "reencrypt":
			f.BoolVar(&maintenance.DryRun, "dry-run", false, "authenticate records without changing them")
		case "reset-password":
			f.BoolVar(&maintenance.ResetMFA, "reset-mfa", false, "reset enrolled factors during account recovery")
		}
	})
	if err != nil {
		return err
	}
	return Maintenance(ctx, c, command, maintenance, runner.Out)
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

func healthProbeWithEnv(ctx context.Context, getenv func(string) string, live bool) error {
	address := cmp.Or(getenv("OLP_OBSERVABILITY_LISTEN_ADDR"), "127.0.0.1:9090")
	host, port, err := listenerAddress(address)
	if err != nil {
		return errors.New("invalid OLP_OBSERVABILITY_LISTEN_ADDR")
	}
	if host == "" {
		host = "127.0.0.1"
		if strings.HasPrefix(address, "[") {
			host = "::1"
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	path := "/health/ready"
	if live {
		path = "/health/live"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(host, strconv.Itoa(port))+path, nil)
	if err != nil {
		return err
	}
	transport := &http.Transport{DialContext: (&net.Dialer{}).DialContext}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("%s probe failed", path)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		if live {
			return fmt.Errorf("liveness probe returned %d", resp.StatusCode)
		}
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
