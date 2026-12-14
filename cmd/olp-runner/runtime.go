package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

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

func (a asset) download(ctx context.Context) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.url, nil)
	if err != nil {
		return nil, err
	}
	client := http.Client{Timeout: 30 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cannot download %s", a.url)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if closeErr := res.Body.Close(); err != nil || closeErr != nil || res.StatusCode != http.StatusOK || protocol.Digest(data) != a.digest {
		return nil, fmt.Errorf("cannot verify %s", a.url)
	}
	return data, nil
}

func registry(ctx context.Context) error {
	packages, err := bundle.Registry(ctx)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(packages)
}

func installRuntime(ctx context.Context, dir string, models []byte) error {
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	for _, a := range assets() {
		data, err := a.download(ctx)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(a.url)), data, 0600); err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(dir, "models.json"), models, 0600)
}

const bunVersion = "1.4.5"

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
	if err != nil || strings.TrimSpace(string(version)) != bunVersion {
		return "", errors.New("Bun " + bunVersion + " required on PATH")
	}
	return real, nil
}

func fileDigest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, copyErr := io.Copy(h, f)
	if err := errors.Join(copyErr, f.Close()); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func runtimeDigest(dir, bun string, pins []asset) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != len(pins)+1 {
		return "", errors.New("invalid runtime directory")
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			return "", errors.New("expected regular runtime files")
		}
	}
	binary, err := fileDigest(bun)
	if err != nil {
		return "", err
	}
	models, err := fileDigest(filepath.Join(dir, "models.json"))
	if err != nil {
		return "", err
	}
	parts := []string{binary, models}
	for _, a := range pins {
		name := filepath.Base(a.url)
		sum, err := fileDigest(filepath.Join(dir, name))
		if err != nil || sum != a.digest {
			return "", fmt.Errorf("invalid runtime file %s", name)
		}
		parts = append(parts, sum)
	}
	return protocol.Digest([]byte(strings.Join(parts, ""))), nil
}
