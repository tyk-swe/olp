package agent

import (
	"cmp"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/code/runner/sandbox"
	"github.com/tyk-swe/olp/internal/domain/ids"
)

const pendingLogin = "pending"

func (c Config) prepare(in protocol.Initialize) (string, string, error) {
	if c.Pairing.Placement == protocol.Managed {
		if in.Identity != "" && !ids.Valid(in.Identity) {
			return "", "", errInvalid
		}
		dir, err := c.managedState()
		if err != nil {
			return "", "", err
		}
		if len(in.State) > 0 {
			if err := os.WriteFile(filepath.Join(dir, "auth.json"), in.State, 0600); err != nil {
				return "", "", errors.Join(err, os.RemoveAll(dir))
			}
		}
		return dir, in.Identity, nil
	}
	if len(in.State) > 0 {
		return "", "", errInvalid
	}
	dir := filepath.Join(c.AccountDir, "state")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", "", err
	}
	data, err := readFile(c.AccountDir, "identity", 36)
	id := string(data)
	if err != nil {
		return "", "", err
	}
	if data != nil && id != pendingLogin && !ids.Valid(id) {
		return "", "", errFailed
	}
	return dir, id, nil
}

func readFile(dir, name string, limit int64) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errFailed
	}
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	actual, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !actual.Mode().IsRegular() || !os.SameFile(info, actual) {
		return nil, errFailed
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errFailed
	}
	return data, nil
}

func saveIdentity(dir, id string) error {
	file, err := os.CreateTemp(dir, ".identity-")
	if err != nil {
		return errFailed
	}
	defer func() { _ = os.Remove(file.Name()) }()
	_, writeErr := file.WriteString(id)
	if file.Close() != nil || writeErr != nil || os.Rename(file.Name(), filepath.Join(dir, "identity")) != nil {
		return errFailed
	}
	return nil
}

func (c Config) managedState() (string, error) {
	if c.Container == nil {
		return sandbox.ManagedStateDir()
	}
	return os.MkdirTemp(cmp.Or(c.Sandbox.State, "/state"), "olp-state-")
}
