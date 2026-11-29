package stdioexec

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

func sealed(path string) (*os.File, string, error) {
	source, err := os.Open(path)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = source.Close() }()
	flags := unix.MFD_CLOEXEC | unix.MFD_ALLOW_SEALING
	fd, err := unix.MemfdCreate("olp-mcp", flags|unix.MFD_EXEC)
	if errors.Is(err, unix.EINVAL) {
		fd, err = unix.MemfdCreate("olp-mcp", flags)
	}
	if err != nil {
		return nil, "", err
	}
	copied := os.NewFile(uintptr(fd), "olp-mcp")
	sum := sha256.New()
	if _, err = io.Copy(io.MultiWriter(copied, sum), source); err == nil {
		_, err = unix.FcntlInt(copied.Fd(), unix.F_ADD_SEALS, unix.F_SEAL_SEAL|unix.F_SEAL_SHRINK|unix.F_SEAL_GROW|unix.F_SEAL_WRITE)
	}
	if err != nil {
		_ = copied.Close()
		return nil, "", err
	}
	return copied, hex.EncodeToString(sum.Sum(nil)), nil
}

func command(copied *os.File, name string) *exec.Cmd {
	return &exec.Cmd{
		Path:        "/proc/self/fd/3",
		Args:        []string{name},
		ExtraFiles:  []*os.File{copied},
		SysProcAttr: &syscall.SysProcAttr{Setpgid: true},
	}
}

func exited(pid int) error {
	for {
		var info unix.Siginfo
		err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

func kill(pid int) { _ = unix.Kill(-pid, unix.SIGKILL) }
