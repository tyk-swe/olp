package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/tyk-swe/olp/internal/code/runner/agent"
	"github.com/tyk-swe/olp/internal/code/runner/bundle"
	"github.com/tyk-swe/olp/internal/code/runner/protocol"
	"github.com/tyk-swe/olp/internal/code/runner/sandbox"
)

type account struct {
	Dir     string           `json:"dir"`
	Pairing protocol.Pairing `json:"pairing"`
}

func snapshot(ctx context.Context, dir string) (protocol.Manifest, sandbox.Config, error) {
	b, err := bundle.Verify(dir)
	if err != nil {
		return protocol.Manifest{}, sandbox.Config{}, errors.New("cannot verify bundle")
	}
	bun, err := bunPath(ctx)
	if err != nil {
		return protocol.Manifest{}, sandbox.Config{}, err
	}
	runtime := filepath.Join(dir, "runtime")
	digest, err := runtimeDigest(runtime, bun, assets())
	if err != nil {
		return protocol.Manifest{}, sandbox.Config{}, err
	}
	data, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	var m protocol.Manifest
	if err != nil || json.Unmarshal(data, &m) != nil || m.Validate() != nil {
		return protocol.Manifest{}, sandbox.Config{}, errors.New("invalid provider manifest")
	}
	expected := bundle.Build{Name: m.Name, Version: m.Version, Source: m.Source, Digest: m.PackageDigest, Pi: m.Pi}
	if b != expected || m.RuntimeDigest != digest {
		return protocol.Manifest{}, sandbox.Config{}, errors.New("manifest does not match snapshot")
	}
	return m, sandbox.Config{Bun: bun, Plugin: filepath.Join(dir, "plugin"), Runtime: runtime, Permissions: m.Permissions}, nil
}

func containsPath(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel)
}

func separate(dir, accountDir string, p sandbox.Permissions) error {
	if containsPath(dir, accountDir) {
		return errors.New("keep the account outside the snapshot")
	}
	for _, path := range slices.Concat(p.Files, p.Executables) {
		real, err := filepath.EvalSymlinks(path)
		if err != nil || containsPath(real, accountDir) || containsPath(accountDir, real) {
			return errors.New("grants must exist and exclude the account directory")
		}
	}
	return nil
}

func absoluteDir(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

func pair(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("pair", flag.ContinueOnError)
	source := flags.String("dir", "", "snapshot directory")
	dest := flags.String("account", "", "new account directory")
	provider := flags.String("provider", "", "provider ID")
	placement := flags.String("placement", "", "paired or managed")
	options := flags.String("options", "", "public options JSON")
	approval := flags.String("approve", "", "approved build digest")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil || flags.NArg() != 0 || *source == "" || *dest == "" || *provider == "" || *placement == "" {
		return errors.New("usage: pair --dir DIR --account NEW --provider ID --placement paired|managed [--options FILE] [--approve DIGEST]")
	}
	dir, err := absoluteDir(*source)
	if err != nil {
		return err
	}
	target, err := filepath.Abs(*dest)
	if err != nil {
		return err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(target))
	if err != nil {
		return err
	}
	path := filepath.Join(parent, filepath.Base(target))
	m, _, err := snapshot(ctx, dir)
	if err != nil {
		return err
	}
	raw, err := object(*options)
	if err != nil {
		return err
	}
	request := pairRequest{dir: dir, path: path, provider: *provider, placement: *placement, options: raw}
	return request.create(ctx, os.Stdout, m, *approval)
}

type pairRequest struct {
	dir, path, provider, placement string
	options                        json.RawMessage
}

func (r pairRequest) create(ctx context.Context, out io.Writer, m protocol.Manifest, approval string) error {
	if err := separate(r.dir, r.path, m.Permissions); err != nil {
		return err
	}
	var random [32]byte
	rand.Read(random[:])
	token := hex.EncodeToString(random[:])
	p := protocol.Pairing{
		Provider: r.provider, Placement: r.placement, BuildDigest: m.Digest(),
		Fingerprint: protocol.Digest([]byte(token)), SettingsDigest: protocol.Digest(r.options),
	}
	if !p.Matches(m) {
		return errors.New("invalid provider or placement")
	}
	if err := confirm(ctx, m, approval); err != nil {
		return err
	}
	if err := os.Mkdir(r.path, 0700); err != nil {
		return err
	}
	if err := save(r.path, account{r.dir, p}, token, r.options); err != nil {
		return errors.Join(err, os.RemoveAll(r.path))
	}
	return json.NewEncoder(out).Encode(p)
}

func confirm(ctx context.Context, m protocol.Manifest, approval string) error {
	if approval != "" {
		if approval != m.Digest() {
			return errors.New("approval does not match the build digest")
		}
		return nil
	}
	if err := json.NewEncoder(os.Stderr).Encode(m); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "Build digest", m.Digest())
	answer, err := readLine(ctx, "Grant exactly these permissions? Type yes to approve ", false)
	if err != nil || answer != "yes" {
		return errors.New("approval required, use --approve BUILD_DIGEST for noninteractive pairing")
	}
	return nil
}

func save(path string, a account, token string, raw json.RawMessage) error {
	data, err := json.Marshal(a)
	if err != nil {
		return err
	}
	for name, content := range map[string][]byte{"account.json": data, "token": []byte(token), "options.json": raw} {
		if err := os.WriteFile(filepath.Join(path, name), content, 0600); err != nil {
			return err
		}
	}
	return nil
}

func load(ctx context.Context, path string) (agent.Config, string, error) {
	invalid := errors.New("invalid account or permissions")
	for _, name := range []string{"account.json", "options.json", "token"} {
		info, err := os.Lstat(filepath.Join(path, name))
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
			return agent.Config{}, "", invalid
		}
	}
	data, err := os.ReadFile(filepath.Join(path, "account.json"))
	var a account
	if err != nil || json.Unmarshal(data, &a) != nil || !filepath.IsAbs(a.Dir) {
		return agent.Config{}, "", invalid
	}
	token, err := os.ReadFile(filepath.Join(path, "token"))
	if err != nil || len(token) != 64 || protocol.Digest(token) != a.Pairing.Fingerprint {
		return agent.Config{}, "", invalid
	}
	raw, err := object(filepath.Join(path, "options.json"))
	if err != nil || protocol.Digest(raw) != a.Pairing.SettingsDigest {
		return agent.Config{}, "", invalid
	}
	m, cfg, err := snapshot(ctx, a.Dir)
	if err != nil {
		return agent.Config{}, "", err
	}
	if !a.Pairing.Matches(m) || separate(a.Dir, path, m.Permissions) != nil {
		return agent.Config{}, "", invalid
	}
	return agent.Config{Pairing: a.Pairing, Spec: m.Name, Options: raw, Sandbox: cfg, AccountDir: path}, string(token), nil
}
