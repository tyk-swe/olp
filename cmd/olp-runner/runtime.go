package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/tyk-swe/olp/internal/code/runner/bundle"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
)

const magpie = "https://raw.githubusercontent.com/yetone/magpie/235802f61a5f63e30ebc08f1ba266bdc1fae8191/"

type asset struct{ url, digest string }

func assets() []asset {
	return []asset{
		{magpie + "internal/plugin/host.js", "be5b04b8c5a7a439c7dc38b4208bb2a78087e107499a6a165b27299813e03281"},
		{magpie + "internal/plugin/pi.js", "3054bbd86a5df506c85772953d5616199cac71c3725327b7c30ea0992103d08e"},
		{magpie + "LICENSE", "79d2c8444715d4bc453ec4f8a0aaf2051a4c1ee5ac08f5bd2e5848aef87c7572"},
	}
}

func registry(ctx context.Context) error {
	packages, err := bundle.Registry(ctx)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(packages)
}

func runtimeAsset(ctx context.Context, a asset) ([]byte, error) {
	dir := cmp.Or(os.Getenv("OLP_RUNNER_RUNTIME_DIR"), "/opt/olp-runner/runtime")
	data, err := os.ReadFile(filepath.Join(dir, filepath.Base(a.url)))
	if errors.Is(err, os.ErrNotExist) {
		return bundle.DownloadVerified(ctx, a.url, 8<<20, a.digest)
	}
	if err != nil {
		return nil, err
	}
	if protocol.Digest(data) != a.digest {
		return nil, errors.New("invalid pre-baked runtime digest")
	}
	return data, nil
}

func installRuntime(ctx context.Context, dir string, models []byte, pins []asset) error {
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	for _, a := range pins {
		data, err := runtimeAsset(ctx, a)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(a.url)), data, 0600); err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(dir, "models.json"), models, 0600)
}

const bunVersion = "1.5.0"

func bunPath(ctx context.Context) (string, error) {
	path, err := exec.LookPath("bun")
	if err != nil {
		return "", errors.New("Bun " + bunVersion + " required on PATH")
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	version, err := exec.CommandContext(ctx, real, "--version").Output()
	if err != nil {
		return "", fmt.Errorf("cannot check Bun version: %w", err)
	}
	if strings.TrimSpace(string(version)) != bunVersion {
		return "", errors.New("Bun " + bunVersion + " required on PATH")
	}
	return real, nil
}

func runtimeDigest(dir, bun string, pins []asset) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	if len(entries) != len(pins)+1 {
		return "", errors.New("invalid runtime directory")
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			return "", errors.New("expected regular runtime files")
		}
	}
	files := []asset{{url: bun}, {url: filepath.Join(dir, "models.json")}}
	for _, a := range pins {
		files = append(files, asset{filepath.Join(dir, filepath.Base(a.url)), a.digest})
	}
	parts := make([]string, 0, len(files))
	for _, file := range files {
		f, err := os.Open(file.url)
		if err != nil {
			return "", err
		}
		sum, readErr := protocol.DigestReader(f)
		if err := errors.Join(readErr, f.Close()); err != nil {
			return "", err
		}
		if file.digest != "" && sum != file.digest {
			return "", fmt.Errorf("invalid runtime file %s", file.url)
		}
		parts = append(parts, sum)
	}
	return protocol.Digest([]byte(strings.Join(parts, ""))), nil
}
