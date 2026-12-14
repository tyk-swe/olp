package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/tyk-swe/olp/internal/code/runner/bundle"
	"github.com/tyk-swe/olp/internal/code/runner/host"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/code/runner/provider"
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
	var values map[string]json.RawMessage
	if json.Unmarshal(data, &values) != nil || values == nil {
		return nil, errors.New("expected a JSON object")
	}
	return data, nil
}

func permissions(path string) (sandbox.Permissions, error) {
	data, err := object(path)
	if err != nil {
		return sandbox.Permissions{}, err
	}
	p := sandbox.Permissions{Origins: []string{}, Files: []string{}, Executables: []string{}}
	if err := json.Unmarshal(data, &p); err != nil {
		return sandbox.Permissions{}, errors.New("invalid permissions file")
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
	m, err := finishStage(ctx, dir, bun, build, data, p)
	if err != nil {
		return errors.Join(err, os.RemoveAll(dir))
	}
	fmt.Fprintln(os.Stderr, "Build digest", m.Digest())
	return json.NewEncoder(os.Stdout).Encode(m)
}

func finishStage(ctx context.Context, dir, bun string, b bundle.Build, models []byte, p sandbox.Permissions) (protocol.Manifest, error) {
	runtime := filepath.Join(dir, "runtime")
	if err := installRuntime(ctx, runtime, models); err != nil {
		return protocol.Manifest{}, err
	}
	digest, err := runtimeDigest(runtime, bun, assets())
	if err != nil {
		return protocol.Manifest{}, err
	}
	ids, err := inspect(ctx, dir, bun, b.Name)
	if err != nil {
		return protocol.Manifest{}, err
	}
	m := protocol.Manifest{Name: b.Name, Version: b.Version, Source: b.Source, PackageDigest: b.Digest, RuntimeDigest: digest, Pi: b.Pi, Providers: ids, Permissions: p}
	if err := m.Validate(); err != nil {
		return protocol.Manifest{}, errors.New("invalid provider manifest")
	}
	data, err := json.Marshal(m)
	if err != nil {
		return protocol.Manifest{}, err
	}
	return m, os.WriteFile(filepath.Join(dir, "manifest.json"), data, 0600)
}

func inspect(ctx context.Context, dir, bun, spec string) (ids []string, retErr error) {
	state, err := os.MkdirTemp("", "olp-inspect-")
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, os.RemoveAll(state)) }()
	limited, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	config := sandbox.Config{Bun: bun, Runtime: filepath.Join(dir, "runtime"), Plugin: filepath.Join(dir, "plugin"), State: state}
	cmd, cleanup, err := config.Command(limited)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	h, err := host.Start(cmd)
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, h.Close()) }()
	rows, err := provider.Init(limited, h, spec, nil)
	if err != nil {
		return nil, errors.New("sandbox inspection failed, check bubblewrap and provider package")
	}
	ids = make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	return ids, nil
}
