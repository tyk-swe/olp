package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/tyk-swe/olp/internal/code/runner/agent"
	"github.com/tyk-swe/olp/internal/code/runner/link"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/code/runner/sandbox"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := run(ctx, os.Args[1:])
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

const usage = "usage: olp-runner registry|stage|pair|login|serve"

func run(ctx context.Context, args []string) error {
	if len(args) > 0 {
		switch args[0] {
		case "-h", "--help":
			_, err := fmt.Fprintln(os.Stderr, usage)
			return err
		case "sandbox-host":
			return sandbox.RunHost()
		case "registry":
			if len(args) == 2 && (args[1] == "-h" || args[1] == "--help") {
				_, err := fmt.Fprintln(os.Stderr, "usage: olp-runner registry")
				return err
			}
			if len(args) == 1 {
				return registry(ctx)
			}
		case "stage":
			return stage(ctx, args[1:])
		case "pair":
			return pair(ctx, args[1:])
		case "login", "serve":
			return operate(ctx, args[0], args[1:])
		}
	}
	return errors.New(usage)
}

func endpoint(server string) (string, error) {
	u, err := url.Parse(server)
	invalid := errors.New("expected an HTTPS server URL or loopback HTTP URL")
	if err != nil || u.Hostname() == "" || u.User != nil || strings.ContainsAny(server, "?#") {
		return "", invalid
	}
	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		if !strings.EqualFold(u.Hostname(), "localhost") && !net.ParseIP(u.Hostname()).IsLoopback() {
			return "", invalid
		}
		u.Scheme = "ws"
	default:
		return "", invalid
	}
	return u.JoinPath(protocol.ConnectPath).String(), nil
}

func lock(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return nil, errors.New("expected a private account directory with mode 0700")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB) != nil {
		return nil, errors.Join(errors.New("cannot lock account, stop any other runner first"), file.Close())
	}
	return file, nil
}

func operate(ctx context.Context, action string, args []string) (retErr error) {
	flags := flag.NewFlagSet(action, flag.ContinueOnError)
	dir := flags.String("account", "", "account directory")
	var server string
	if action == "serve" {
		flags.StringVar(&server, "server", "", "HTTPS server URL")
	}
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil || flags.NArg() != 0 || *dir == "" {
		return errors.New("usage: login --account DIR or serve --account DIR --server URL")
	}
	path, err := absoluteDir(*dir)
	if err != nil {
		return err
	}
	file, err := lock(path)
	if err != nil {
		return err
	}
	defer func() { retErr = errors.Join(retErr, file.Close()) }()
	if action == "login" {
		cfg, _, err := load(ctx, path)
		if err != nil {
			return err
		}
		return login(ctx, cfg)
	}
	target, err := endpoint(server)
	if err != nil {
		return err
	}
	return serve(ctx, path, target)
}

func serve(ctx context.Context, path, target string) error {
	backoff := time.Second
	for ctx.Err() == nil {
		cfg, token, err := load(ctx, path)
		if err != nil {
			return err
		}
		if err := preflight(ctx, cfg); err != nil {
			return err
		}
		a, err := agent.New(ctx, cfg)
		if err != nil {
			return errors.New("cannot initialize account")
		}
		fmt.Fprintln(os.Stderr, "Connecting runner to server")
		started := time.Now()
		linkErr := link.Serve(a.Context(), target, token, a)
		delay := backoff
		if time.Since(started) >= 10*time.Second {
			delay = time.Second
		}
		backoff = min(30*time.Second, delay*2)
		stopped := a.Context().Err() != nil
		if err := a.Close(); err != nil {
			return errors.New("cannot close runner")
		}
		if ctx.Err() != nil {
			return nil
		}
		if stopped {
			fmt.Fprintln(os.Stderr, "Provider host stopped, reconnecting in", delay)
		} else {
			fmt.Fprintln(os.Stderr, linkErr, "retrying in", delay)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(delay):
		}
	}
	return nil
}

func preflight(ctx context.Context, cfg agent.Config) error {
	if cfg.Pairing.Placement == protocol.Paired {
		state := filepath.Join(cfg.AccountDir, "state")
		if err := os.MkdirAll(state, 0700); err != nil {
			return err
		}
		return checkSandbox(ctx, cfg.Sandbox, state)
	}
	state, err := os.MkdirTemp("/dev/shm", "olp-state-")
	if err != nil {
		return err
	}
	return errors.Join(checkSandbox(ctx, cfg.Sandbox, state), os.RemoveAll(state))
}

func checkSandbox(ctx context.Context, cfg sandbox.Config, state string) error {
	check := cfg
	check.State = state
	_, cleanup, err := check.Command(ctx)
	if err != nil {
		return err
	}
	cleanup()
	return nil
}
