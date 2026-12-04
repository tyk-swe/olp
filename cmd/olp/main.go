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

	"github.com/tyk-swe/olp/internal/operatorcli"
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
	if err := run(ctx, os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		if !operatorcli.WriteJSONError(os.Stderr, err) {
			fmt.Fprintln(os.Stderr, "olp:", err)
		}
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) > 0 {
		if operatorcli.Handles(args[0]) {
			return (operatorcli.Runner{Getenv: os.Getenv, Out: os.Stdout, Err: os.Stderr}).Run(ctx, args)
		}
		switch args[0] {
		case "version", "--version":
			fmt.Printf("olp %s\n", Version)
			return nil
		case "help", "--help", "-h":
			fmt.Println(cliUsage)
			return nil
		case "account":
			if len(args) < 4 || args[1] != "reset-password" || strings.HasPrefix(args[2], "-") || strings.HasPrefix(args[3], "-") {
				return errors.New("usage: olp account reset-password EMAIL PASSWORD_FILE [--reset-mfa] [flags]")
			}
			maintenance := MaintenanceOptions{AccountEmail: args[2], PasswordFile: args[3]}
			var options []string
			options, maintenance.ResetMFA = resetMFA(args[4:])
			c, err := Parse(append([]string{"all"}, options...), os.Getenv, os.Stderr)
			if err != nil {
				return err
			}
			return Maintenance(ctx, c, "reset-password", maintenance, os.Stdout)
		case "migrate", "doctor", "master-key":
			command, options := args[0], args[1:]
			var maintenance MaintenanceOptions
			var extraFlags func(*flag.FlagSet)
			if command == "master-key" {
				if len(options) == 0 || (options[0] != "status" && options[0] != "reencrypt" && options[0] != "verify-retirement") {
					return errors.New("usage: olp master-key <status|reencrypt|verify-retirement> [flags]")
				}
				command, options = options[0], options[1:]
				if command == "verify-retirement" {
					if len(options) == 0 {
						return errors.New("usage: olp master-key verify-retirement VERSION [flags]")
					}
					version, err := strconv.Atoi(options[0])
					if err != nil || version < 1 {
						return errors.New("retirement version must be a positive integer")
					}
					maintenance.RetirementVersion, options = version, options[1:]
				}
				if command == "reencrypt" {
					extraFlags = func(f *flag.FlagSet) {
						f.BoolVar(&maintenance.DryRun, "dry-run", false, "authenticate records without changing them")
					}
				}
			}
			if command == "doctor" {
				extraFlags = func(f *flag.FlagSet) {
					f.BoolVar(&maintenance.SkipConsole, "skip-console", false, "skip static console asset verification")
				}
			}
			c, err := parseWithFlags(append([]string{"all"}, options...), os.Getenv, os.Stderr, extraFlags)
			if err != nil {
				return err
			}
			return Maintenance(ctx, c, command, maintenance, os.Stdout)
		case "init-secrets":
			return initSecrets(args[1:], os.Stdout)
		case "setup-token":
			if len(args) != 1 {
				return errors.New("setup-token takes no arguments")
			}
			return setupToken(os.Getenv, os.Stdout)
		case "health-probe":
			if len(args) != 1 {
				return errors.New("health-probe takes no arguments")
			}
			return healthProbe(ctx)
		case "internal-pre-stop":
			f := flag.NewFlagSet(args[0], flag.ContinueOnError)
			seconds := f.Uint("seconds", 10, "pre-stop delay")
			if err := f.Parse(args[1:]); err != nil {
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
	}
	c, err := Parse(args, os.Getenv, os.Stderr)
	if err != nil {
		return err
	}
	log := slog.New(telemetry.LogHandler(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: c.LogLevel})))
	return Run(ctx, c, log)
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
