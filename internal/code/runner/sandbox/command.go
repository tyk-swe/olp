package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"

	"github.com/tyk-swe/olp/internal/code/runner/protocol"
)

type Config struct {
	Bun, Runtime, Plugin, State string
	Permissions                 protocol.Permissions
}

const sandboxHome = "/sandbox-home"

const ca = "/etc/ssl/certs/ca-certificates.crt"

func (c Config) Check() error {
	if runtime.GOOS != "linux" {
		return errors.New("provider sandbox requires Linux")
	}
	if err := c.Permissions.Validate(); err != nil {
		return err
	}
	for _, file := range append([]string{"/usr/bin/bwrap", c.Bun}, c.Permissions.Executables...) {
		if err := regular(file, true); err != nil {
			return err
		}
	}
	return nil
}

func (c Config) Command(ctx context.Context) (*exec.Cmd, func(), error) {
	if err := c.Check(); err != nil {
		return nil, nil, err
	}
	runner, err := os.Executable()
	if err != nil {
		return nil, nil, err
	}
	mounts, err := c.mounts(runner)
	if err != nil {
		return nil, nil, err
	}
	proxy, cleanup, err := startProxy(ctx, c.Permissions.Origins)
	if err != nil {
		return nil, nil, err
	}
	args := []string{
		"--unshare-all", "--unshare-user", "--disable-userns", "--die-with-parent", "--new-session",
		"--clearenv", "--setenv", "HOME", sandboxHome, "--dir", sandboxHome, "--setenv", "PATH", "/bin",
		"--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp", "--ro-bind", proxy, "/proxy",
	}
	args = append(args, mounts...)
	args = append(args, "--remount-ro", "/", "--chdir", "/runtime", "--", "/bin/olp-runner", "sandbox-host")
	cmd := exec.CommandContext(ctx, "/usr/bin/bwrap", args...)
	cmd.Env = []string{}
	return cmd, cleanup, nil
}

func (c Config) mounts(runner string) ([]string, error) {
	for _, dir := range []string{c.Runtime, c.Plugin} {
		if err := checkTree(dir, codeTree); err != nil {
			return nil, err
		}
	}
	if err := checkTree(c.State, stateTree); err != nil {
		return nil, err
	}
	if overlaps(c.State, c.Plugin) || overlaps(c.State, c.Runtime) {
		return nil, errors.New("sandbox state must be separate from code")
	}
	for _, file := range []string{ca, filepath.Join(c.Runtime, "host.js"), filepath.Join(c.Runtime, "pi.js"), filepath.Join(c.Runtime, "models.json")} {
		if err := regular(file, false); err != nil {
			return nil, err
		}
	}
	executables, err := c.executableMounts()
	if err != nil {
		return nil, err
	}
	programs := append([]string{runner, c.Bun}, c.Permissions.Executables...)
	libs, err := libraries(programs)
	if err != nil {
		return nil, err
	}
	args := []string{
		"--ro-bind", runner, "/bin/olp-runner", "--ro-bind", c.Bun, "/bin/bun",
		"--ro-bind", ca, ca, "--ro-bind", c.Runtime, "/runtime",
		"--ro-bind", c.Plugin, "/plugin", "--bind", c.State, "/state",
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	for _, file := range c.Permissions.Files {
		if err := checkTree(file, grantTree); err != nil {
			return nil, err
		}
		if overlaps(file, c.State) {
			return nil, errors.New("file grant overlaps state")
		}
		args = append(args, "--ro-bind", file, file)
		if ContainsPath(home, file) {
			args = append(args, "--ro-bind", file, sandboxHome+strings.TrimPrefix(file, home))
		}
	}
	return append(append(args, executables...), libs...), nil
}

func (c Config) executableMounts() ([]string, error) {
	var args []string
	for _, exe := range c.Permissions.Executables {
		real, err := filepath.EvalSymlinks(exe)
		if err != nil {
			return nil, err
		}
		system := filepath.Dir(exe) == "/usr/bin" || filepath.Dir(exe) == "/bin"
		if overlaps(real, c.State) || protocol.Shell(filepath.Base(real)) || real != exe && !system ||
			!protocol.SafeGrant(real, false) && !(system && strings.HasPrefix(real, "/usr/lib/")) {
			return nil, fmt.Errorf("unsafe executable target %q", real)
		}
		args = append(args, "--ro-bind", real, exe)
		if filepath.Dir(exe) != "/bin" {
			args = append(args, "--symlink", exe, "/bin/"+filepath.Base(exe))
		}
	}
	return args, nil
}

func overlaps(a, b string) bool {
	return ContainsPath(a, b) || ContainsPath(b, a)
}

func ContainsPath(root, file string) bool {
	rel, err := filepath.Rel(root, file)
	return err == nil && filepath.IsLocal(rel)
}

func regular(file string, executable bool) error {
	info, err := os.Stat(file)
	if err != nil {
		return err
	}
	if !filepath.IsAbs(file) || !info.Mode().IsRegular() || executable && info.Mode().Perm()&0111 == 0 {
		return fmt.Errorf("invalid sandbox file %q", file)
	}
	return nil
}

type treeKind int

const (
	grantTree treeKind = iota
	codeTree
	stateTree
)

func checkTree(root string, kind treeKind) error {
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	privateState := kind == stateTree && filepath.Dir(root) == "/dev/shm" && strings.HasPrefix(filepath.Base(root), "olp-state-")
	if root != real || !privateState && !protocol.SafePath(root) {
		return fmt.Errorf("unsafe sandbox path %q", root)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	if ContainsPath(root, home) || ContainsPath(root, cwd) {
		return fmt.Errorf("sandbox grant includes home or workspace %q", root)
	}
	info, err := os.Stat(root)
	if err != nil {
		return err
	}
	if privateState && info.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("managed state must be private %q", root)
	}
	if kind == grantTree {
		if err := checkDataPath(home, root, info); err != nil {
			return err
		}
	}
	return filepath.WalkDir(root, func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if kind == grantTree {
			return checkGrantEntry(info, file, d)
		}
		if d.IsDir() || d.Type().IsRegular() && file != root {
			return nil
		}
		if kind == codeTree && file != root && d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		return fmt.Errorf("unsupported sandbox entry %q", file)
	})
}

func checkDataPath(home, root string, info fs.FileInfo) error {
	if !protocol.SafeGrant(root, true) {
		return fmt.Errorf("unsafe file grant %q", root)
	}
	if strings.Contains(root, "/.config/") {
		config := filepath.Join(home, ".config")
		if !ContainsPath(config, root) || filepath.Dir(root) == config && !info.IsDir() {
			return fmt.Errorf("expected a local application configuration directory or a file inside one %q", root)
		}
	}
	if !ContainsPath(home, root) {
		return nil
	}
	parent, err := os.Stat(home)
	if err != nil {
		return err
	}
	if !sameDevice(parent, info) {
		return fmt.Errorf("cross-device home grant %q", root)
	}
	return nil
}

func sameDevice(a, b fs.FileInfo) bool {
	first, ok := a.Sys().(*syscall.Stat_t)
	second, valid := b.Sys().(*syscall.Stat_t)
	return ok && valid && first.Dev == second.Dev
}

func checkGrantEntry(root fs.FileInfo, file string, d fs.DirEntry) error {
	if protocol.Sensitive(d.Name()) || strings.HasSuffix(d.Name(), ".sock") || !d.IsDir() && !d.Type().IsRegular() {
		return fmt.Errorf("unsupported file grant entry %q", file)
	}
	info, err := d.Info()
	if err != nil {
		return err
	}
	entry, valid := info.Sys().(*syscall.Stat_t)
	if !valid || !sameDevice(root, info) || !d.IsDir() && (entry.Nlink != 1 || info.Mode().Perm()&0111 != 0) {
		return fmt.Errorf("unsupported file grant %q", file)
	}
	return nil
}

func ManagedStateDir() (string, error) { return os.MkdirTemp("/dev/shm", "olp-state-") }
