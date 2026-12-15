package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/tyk-swe/olp/internal/code/runner/bundle"
	"golang.org/x/sys/unix"
)

type stageProxy struct {
	HTTP, HTTPS string
}

// bundle.Stage clears the environment of npm and Git. On noexec tmpfs, symlinks
// to the runner can forward just the proxies without installing shell scripts.
func stagePackage(ctx context.Context, dir, source string, pi bool) (build bundle.Build, retErr error) {
	proxy := stageProxy{os.Getenv("HTTP_PROXY"), os.Getenv("HTTPS_PROXY")}
	if proxy == (stageProxy{}) {
		return bundle.Stage(ctx, dir, source, pi)
	}
	tools := filepath.Join(filepath.Dir(dir), "tools")
	if err := os.Mkdir(tools, 0700); err != nil {
		return bundle.Build{}, err
	}
	defer func() { retErr = errors.Join(retErr, os.RemoveAll(tools)) }()
	self, err := os.Executable()
	if err != nil {
		return bundle.Build{}, err
	}
	for _, tool := range []string{"npm", "git"} {
		if err := os.Symlink(self, filepath.Join(tools, tool)); err != nil {
			return bundle.Build{}, err
		}
	}
	data, err := json.Marshal(proxy)
	if err != nil {
		return bundle.Build{}, err
	}
	if err := os.WriteFile(filepath.Join(tools, "proxy.json"), data, 0600); err != nil {
		return bundle.Build{}, err
	}
	path := os.Getenv("PATH")
	if err := os.Setenv("PATH", tools+":"+path); err != nil {
		return bundle.Build{}, err
	}
	defer func() { retErr = errors.Join(retErr, os.Setenv("PATH", path)) }()
	return bundle.Stage(ctx, dir, source, pi)
}

func runStageTool(args []string) error {
	tools := filepath.Join(os.Getenv("HOME"), "..", "..", "tools")
	data, err := os.ReadFile(filepath.Join(tools, "proxy.json"))
	if err != nil {
		return err
	}
	var proxy stageProxy
	if err := json.Unmarshal(data, &proxy); err != nil {
		return err
	}
	path := strings.TrimPrefix(os.Getenv("PATH"), tools+":")
	if err := os.Setenv("PATH", path); err != nil {
		return err
	}
	binary, err := exec.LookPath(args[0])
	if err != nil {
		return err
	}
	env := append(os.Environ(), "HTTP_PROXY="+proxy.HTTP, "HTTPS_PROXY="+proxy.HTTPS)
	return unix.Exec(binary, args, env)
}
