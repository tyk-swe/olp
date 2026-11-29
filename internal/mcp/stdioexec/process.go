package stdioexec

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"
)

const drainTime = time.Second

type Process struct {
	Stdin  io.WriteCloser
	Stdout io.ReadCloser
	cmd    *exec.Cmd
	done   chan struct{}
	stop   sync.Once
	mu     sync.Mutex
	cancel context.CancelFunc
}

func (d *Directory) sealedCommand(name, digest string) (*exec.Cmd, *os.File, error) {
	path, _, err := d.lookup(name)
	if errors.Is(err, ErrUnknown) {
		return nil, nil, ErrChanged
	}
	if err != nil {
		return nil, nil, err
	}
	copied, copiedDigest, err := sealed(path)
	if err != nil {
		return nil, nil, err
	}
	if copiedDigest != digest {
		_ = copied.Close()
		return nil, nil, ErrChanged
	}
	cmd := command(copied, name)
	cmd.Dir, cmd.Env = d.dir, []string{}
	return cmd, copied, nil
}

func (d *Directory) Start(ctx context.Context, name, digest string, timeout time.Duration) (*Process, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cmd, copied, err := d.sealedCommand(name, digest)
	if err != nil {
		return nil, err
	}
	defer func() { _ = copied.Close() }()
	cmd.Stderr, cmd.WaitDelay = io.Discard, time.Second
	stdinReader, stdin, stdinErr := os.Pipe()
	if stdinErr != nil {
		return nil, stdinErr
	}
	stdout, stdoutWriter, stdoutErr := os.Pipe()
	if stdoutErr != nil {
		_ = stdinReader.Close()
		_ = stdin.Close()
		return nil, stdoutErr
	}
	cmd.Stdin, cmd.Stdout = stdinReader, stdoutWriter
	startErr := cmd.Start()
	_ = stdinReader.Close()
	_ = stdoutWriter.Close()
	if startErr != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, startErr
	}
	operation, cancel := context.WithTimeout(ctx, timeout)
	process := &Process{Stdin: stdin, Stdout: stdout, cmd: cmd, done: make(chan struct{}), cancel: cancel}
	go process.reap(stdout)
	go func() { <-operation.Done(); _ = process.Close() }()
	return process, nil
}

func (p *Process) reap(stdout *os.File) {
	_ = exited(p.cmd.Process.Pid)
	p.mu.Lock()
	kill(p.cmd.Process.Pid)
	_ = stdout.SetReadDeadline(time.Now().Add(drainTime))
	_ = p.cmd.Wait()
	close(p.done)
	p.mu.Unlock()
}

func (p *Process) Close() error {
	p.cancel()
	p.stop.Do(func() {
		_ = p.Stdin.Close()
		_ = p.Stdout.Close()
		p.mu.Lock()
		select {
		case <-p.done:
		default:
			kill(p.cmd.Process.Pid)
		}
		p.mu.Unlock()
	})
	<-p.done
	return nil
}
