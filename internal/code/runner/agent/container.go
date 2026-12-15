package agent

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"unsafe"

	"github.com/tyk-swe/olp/internal/code/runner/sandbox"
	"golang.org/x/sys/unix"
)

type Container struct {
	RunnerID                       string
	HTTPProxy, HTTPSProxy, NoProxy string
}

func (c Config) command(ctx context.Context, paths sandbox.Config) (*exec.Cmd, func(), error) {
	if c.Container == nil {
		return paths.Command(ctx)
	}
	cmd := exec.CommandContext(ctx, paths.Bun, "--no-install", "--no-env-file", filepath.Join(paths.Runtime, "host.js"))
	cmd.Dir = paths.Runtime
	cmd.Stderr = &diagnostics{out: os.Stderr}
	cmd.Env = []string{"HOME=/state", "PATH=/usr/local/bin:/bin", "LANG=C.UTF-8"}
	for name, value := range map[string]string{"HTTP_PROXY": c.Container.HTTPProxy, "HTTPS_PROXY": c.Container.HTTPSProxy, "NO_PROXY": c.Container.NoProxy} {
		if value != "" {
			cmd.Env = append(cmd.Env, name+"="+value)
		}
	}
	return cmd, func() {}, nil
}

func startProcess(cmd *exec.Cmd, offline bool) error {
	if !offline {
		return cmd.Start()
	}
	result := make(chan error, 1)
	go func() {
		// The child inherits this thread’s filter. Exit locked to retire the thread.
		runtime.LockOSThread()
		if err := denyNetwork(); err != nil {
			result <- err
			return
		}
		result <- cmd.Start()
	}()
	return <-result
}

func denyNetwork() error {
	arch := map[string]uint32{"amd64": unix.AUDIT_ARCH_X86_64, "arm64": unix.AUDIT_ARCH_AARCH64}[runtime.GOARCH]
	if arch == 0 {
		return errors.New("unsupported offline inspection architecture")
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return err
	}
	rules := []unix.SockFilter{
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 4},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: arch, Jf: 5},
		{Code: unix.BPF_LD | unix.BPF_W | unix.BPF_ABS, K: 0},
		{Code: unix.BPF_JMP | unix.BPF_JGE | unix.BPF_K, K: 0x40000000, Jt: 3},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: unix.SYS_SOCKET, Jt: 2},
		{Code: unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K, K: unix.SYS_IO_URING_SETUP, Jt: 1},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ALLOW},
		{Code: unix.BPF_RET | unix.BPF_K, K: unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)},
	}
	filter := unix.SockFprog{Len: uint16(len(rules)), Filter: &rules[0]}
	_, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, 0, uintptr(unsafe.Pointer(&filter)))
	if errno != 0 {
		return errno
	}
	return nil
}
