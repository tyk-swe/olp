package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/tyk-swe/olp/internal/code/runner/bundle"
	"github.com/tyk-swe/olp/internal/code/runner/link"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
)

type redemption struct {
	AllowedOrigins []string          `json:"allowed_origins"`
	Manifest       protocol.Manifest `json:"manifest"`
	Provider       string            `json:"provider"`
	RunnerToken    string            `json:"runner_token"`
	Options        json.RawMessage   `json:"options,omitempty"`
	BundleURL      string            `json:"bundle_url"`
	BundleDigest   string            `json:"bundle_digest"`
	Source         string            `json:"source"`
}

func connect(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("connect", flag.ContinueOnError)
	server := flags.String("server", "", "HTTPS server URL")
	code := flags.String("code", "", "single-use connect code")
	base := flags.String("dir", "", "parent directory for the paired runner")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil || flags.NArg() != 0 || *server == "" || *code == "" {
		return errors.New("usage: connect --server URL --code TOKEN [--dir BASE_DIR]")
	}
	path, err := setupAccount(ctx, strings.TrimRight(*server, "/"), *code, *base, assets(), func(m protocol.Manifest, origins []string) error { return confirm(ctx, m, origins, "") })
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Paired account saved in %q\n", path)
	if err := operate(ctx, "login", []string{"--account", path}); err != nil {
		return err
	}
	return operate(ctx, "serve", []string{"--account", path, "--server", *server})
}

func privateDir(base string) (string, error) {
	if base == "" {
		config, err := os.UserConfigDir()
		if err != nil {
			return "", err
		}
		return privateDir(filepath.Join(config, "olp-runner"))
	}
	if err := os.MkdirAll(base, 0700); err != nil {
		return "", err
	}
	parent, err := absoluteDir(base)
	if err != nil {
		return "", err
	}
	return os.MkdirTemp(parent, "paired-")
}

func setupAccount(ctx context.Context, server, code, base string, pins []asset, approve func(protocol.Manifest, []string) error) (string, error) {
	if _, err := link.Endpoint(server); err != nil {
		return "", err
	}
	root, err := privateDir(base)
	if err != nil {
		return "", err
	}
	path, err := redeem(ctx, server, code, root, pins, approve)
	if err != nil {
		return "", errors.Join(err, os.RemoveAll(root))
	}
	return path, nil
}

func redeem(ctx context.Context, server, code, root string, pins []asset, approve func(protocol.Manifest, []string) error) (string, error) {
	body, err := json.Marshal(struct {
		Code string `json:"code"`
	}{code})
	if err != nil {
		return "", err
	}
	data, err := request(ctx, server+runnerAPI+"connect-tokens/redeem", "", body, 1<<20)
	if err != nil {
		return "", err
	}
	var r redemption
	if json.Unmarshal(data, &r) != nil || r.Manifest.Validate() != nil || protocol.ValidateOrigins(r.AllowedOrigins) != nil || len(r.RunnerToken) != 64 {
		return "", errors.New("invalid connect response")
	}
	options, err := optionsObject([]byte(cmp.Or(string(r.Options), "{}")))
	if err != nil {
		return "", err
	}
	p := runnerPairing(r.Manifest, r.Provider, protocol.Paired, r.RunnerToken, options)
	if !p.Matches(r.Manifest) {
		return "", errors.New("invalid paired provider")
	}
	dir, path := filepath.Join(root, "bundle"), filepath.Join(root, "account")
	if err := r.prepare(ctx, server, dir, pins); err != nil {
		return "", err
	}
	m, _, err := verifySnapshot(ctx, dir, pins)
	if err != nil {
		return "", err
	}
	if !p.Matches(m) {
		return "", errors.New("snapshot differs from redeemed manifest")
	}
	if err := separate(dir, path, m.Permissions); err != nil {
		return "", err
	}
	if err := approve(m, r.AllowedOrigins); err != nil {
		return "", err
	}
	if err := os.Mkdir(path, 0700); err != nil {
		return "", err
	}
	return path, save(path, account{dir, p, r.AllowedOrigins}, r.RunnerToken, options)
}

func (r redemption) prepare(ctx context.Context, server, dir string, pins []asset) error {
	if r.BundleURL != "" || r.BundleDigest != "" {
		target := cmp.Or(r.BundleURL, server+runnerAPI+"bundles/"+r.BundleDigest)
		return fetchBundle(ctx, server, target, r.RunnerToken, r.BundleDigest, dir)
	}
	source := protocol.StageInput{Source: cmp.Or(r.Source, r.Manifest.Source), IncludePi: r.Manifest.Pi}
	if err := source.Validate(); err != nil {
		return err
	}
	bun, err := bunPath(ctx)
	if err != nil {
		return err
	}
	build, err := bundle.Stage(ctx, dir, source.Source, source.IncludePi)
	if err != nil {
		return errors.New("cannot stage provider source")
	}
	_, _, err = finishStage(ctx, dir, bun, build, []byte("{}"), r.Manifest.Permissions, containerRunner{pins: pins})
	return err
}
