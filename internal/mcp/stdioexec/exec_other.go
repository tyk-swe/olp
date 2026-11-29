//go:build !linux

package stdioexec

import (
	"errors"
	"os"
	"os/exec"
)

var errUnsupported = errors.New("native MCP executables run only on Linux")

func sealed(string) (*os.File, string, error) { return nil, "", errUnsupported }

func command(*os.File, string) *exec.Cmd { return nil }

func exited(int) error { return errUnsupported }

func kill(int) {}
