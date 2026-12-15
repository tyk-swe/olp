package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/tyk-swe/olp/internal/code/runner/agent"
	"github.com/tyk-swe/olp/internal/code/runner/bundle"
	"github.com/tyk-swe/olp/internal/code/runner/bundles"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/code/runner/sandbox"
)

func object(path string) (json.RawMessage, error) {
	if path == "" {
		return json.RawMessage("{}"), nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return optionsObject(data)
}

func optionsObject(data []byte) (json.RawMessage, error) {
	var values map[string]json.RawMessage
	if json.Unmarshal(data, &values) != nil || values == nil {
		return nil, errors.New("expected a JSON object")
	}
	return data, nil
}

func permissions(path string) (protocol.Permissions, error) {
	data, err := object(path)
	if err != nil {
		return protocol.Permissions{}, err
	}
	p := protocol.Permissions{Origins: []string{}, Files: []string{}, Executables: []string{}}
	if err := json.Unmarshal(data, &p); err != nil {
		return protocol.Permissions{}, errors.New("invalid permissions file")
	}
	return p, p.Validate()
}

func stage(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("stage", flag.ContinueOnError)
	source := flags.String("source", "", "local path, community: provider, npm: package or pinned git+ URL")
	dest := flags.String("dir", "", "new snapshot directory")
	pi := flags.Bool("pi", false, "include Pi")
	grants := flags.String("permissions", "", "requested permissions JSON")
	models := flags.String("models", "", "models snapshot JSON")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil || flags.NArg() != 0 || *source == "" || *dest == "" {
		return errors.New("usage: stage --source SOURCE --dir NEW [--pi] [--permissions FILE] [--models FILE]")
	}
	p, err := permissions(*grants)
	if err != nil {
		return err
	}
	data, err := object(*models)
	if err != nil {
		return err
	}
	bun, err := bunPath(ctx)
	if err != nil {
		return err
	}
	dir, err := filepath.Abs(*dest)
	if err != nil {
		return err
	}
	build, err := bundle.Stage(ctx, dir, *source, *pi)
	if err != nil {
		return fmt.Errorf("package staging failed, %s", bundle.StageReason(err))
	}
	m, _, err := finishStage(ctx, dir, bun, build, data, p, containerRunner{pins: assets()})
	if err != nil {
		return errors.Join(err, os.RemoveAll(dir))
	}
	fmt.Fprintln(os.Stderr, "Build digest", m.Digest())
	return json.NewEncoder(os.Stdout).Encode(m)
}

func finishStage(ctx context.Context, dir, bun string, b bundle.Build, models []byte, p protocol.Permissions, runner containerRunner) (protocol.Manifest, []bundles.ProviderEndpoints, error) {
	runtime := filepath.Join(dir, "runtime")
	if err := installRuntime(ctx, runtime, models, runner.pins); err != nil {
		return protocol.Manifest{}, nil, err
	}
	digest, err := runtimeDigest(runtime, bun, runner.pins)
	if err != nil {
		return protocol.Manifest{}, nil, err
	}
	cfg := agent.Config{Spec: b.Name, Sandbox: sandbox.Config{Bun: bun, Runtime: runtime, Plugin: filepath.Join(dir, "plugin"), State: runner.state}}
	if runner.state != "" {
		cfg.Container = &agent.Container{}
	}
	ids, endpoints, err := agent.InspectDetails(ctx, cfg)
	if err != nil {
		return protocol.Manifest{}, nil, err
	}
	m := protocol.Manifest{Name: b.Name, Version: b.Version, Source: b.Source, PackageDigest: b.Digest, RuntimeDigest: digest, Pi: b.Pi, Providers: ids, Permissions: p}
	if err := m.Validate(); err != nil {
		return protocol.Manifest{}, nil, errors.New("invalid provider manifest")
	}
	data, err := json.Marshal(m)
	if err != nil {
		return protocol.Manifest{}, nil, err
	}
	return m, endpoints, os.WriteFile(filepath.Join(dir, "manifest.json"), data, 0600)
}
