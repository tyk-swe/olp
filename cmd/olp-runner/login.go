package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/tyk-swe/olp/internal/code/runner/agent"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
)

func readLine(ctx context.Context, label string, hidden bool) (input string, retErr error) {
	fd := int(os.Stdin.Fd())
	term, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil || term.Lflag&unix.ICANON == 0 {
		return "", errors.New("interactive terminal required")
	}
	if hidden {
		quiet := *term
		quiet.Lflag &^= unix.ECHO
		if err := unix.IoctlSetTermios(fd, unix.TCSETS, &quiet); err != nil {
			return "", err
		}
		defer func() {
			if err := unix.IoctlSetTermios(fd, unix.TCSETS, term); err != nil {
				input = ""
				retErr = errors.Join(retErr, fmt.Errorf("cannot restore terminal settings: %w", err))
			}
			fmt.Fprintln(os.Stderr)
		}()
	}
	fmt.Fprint(os.Stderr, label)
	for ctx.Err() == nil {
		n, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, 200)
		if errors.Is(err, unix.EINTR) || n == 0 && err == nil {
			continue
		}
		if err != nil {
			return "", err
		}
		if err := ctx.Err(); err != nil {
			return "", err
		}
		var line [4096]byte
		count, err := os.Stdin.Read(line[:])
		if err != nil || count == 0 || line[count-1] != '\n' {
			return "", context.Canceled
		}
		value := string(line[:count-1])
		if value == "/cancel" {
			return "", context.Canceled
		}
		return value, nil
	}
	return "", ctx.Err()
}

func choose(ctx context.Context, count int) (int, error) {
	line, err := readLine(ctx, "Select a number ", false)
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || n < 1 || n > count {
		return 0, errors.New("invalid selection")
	}
	return n - 1, nil
}

func answer(ctx context.Context, r protocol.Result) (string, error) {
	for _, text := range []string{r.URL, r.Message, r.Prompt.Message, r.Prompt.Placeholder} {
		if text != "" {
			fmt.Fprintf(os.Stderr, "%q\n", text)
		}
	}
	if r.Prompt.Type == "select" {
		for i, choice := range r.Prompt.Options {
			fmt.Fprintf(os.Stderr, "%d. %q\n", i+1, choice.Label)
		}
		i, err := choose(ctx, len(r.Prompt.Options))
		if err != nil {
			return "", err
		}
		return r.Prompt.Options[i].Value, nil
	}
	if r.Prompt.Type == "confirm" {
		return readLine(ctx, "Press Enter to continue ", false)
	}
	return readLine(ctx, "Answer (hidden) ", true)
}

func login(ctx context.Context, cfg agent.Config) (retErr error) {
	if cfg.Pairing.Placement != protocol.Paired {
		return errors.New("local login requires paired placement")
	}
	a, err := agent.New(ctx, cfg)
	if err != nil {
		return errors.New("cannot open account")
	}
	defer func() {
		if err := a.Close(); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("cannot close runner: %w", err))
		}
	}()
	initial, err := a.Initialize(ctx, protocol.Initialize{Pairing: cfg.Pairing})
	if err != nil {
		return fmt.Errorf("cannot initialize provider: %w", err)
	}
	status := initial.Result.Status
	if status.SignedIn {
		fmt.Fprintln(os.Stderr, "Already signed in")
		return nil
	}
	if len(status.Methods) == 0 {
		return errors.New("no sign-in methods available")
	}
	fmt.Fprintln(os.Stderr, "Type /cancel to stop")
	for i, m := range status.Methods {
		fmt.Fprintf(os.Stderr, "%d. %q\n", i+1, m.Label)
	}
	method, err := choose(ctx, len(status.Methods))
	if err != nil {
		return err
	}
	cmd := protocol.Command{Kind: protocol.KindStart, Method: method}
	for {
		next, err := a.Command(ctx, cmd)
		if err != nil {
			return errors.New("sign-in failed")
		}
		if next.Result.Status.SignedIn {
			fmt.Fprintln(os.Stderr, "Signed in")
			return nil
		}
		if next.Result.Prompt == nil {
			return errors.New("missing sign-in prompt")
		}
		value, err := answer(ctx, next.Result)
		if err != nil {
			_, _ = a.Command(ctx, protocol.Command{Kind: protocol.KindCancel, Step: next.Result.Step})
			return err
		}
		cmd = protocol.Command{Kind: protocol.KindAnswer, Step: next.Result.Step, Answer: value}
	}
}
