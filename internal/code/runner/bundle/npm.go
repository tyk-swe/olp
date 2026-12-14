package bundle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

type manifest struct {
	Type         string            `json:"type,omitempty"`
	Name         string            `json:"name,omitempty"`
	Version      string            `json:"version,omitempty"`
	Main         string            `json:"main,omitempty"`
	Module       string            `json:"module,omitempty"`
	Dependencies map[string]string `json:"dependencies,omitempty"`
	Optional     map[string]string `json:"optionalDependencies,omitempty"`
	Peers        map[string]string `json:"peerDependencies,omitempty"`
}

const packageName = `(?:@[a-zA-Z0-9][a-zA-Z0-9._-]*/)?[a-zA-Z0-9][a-zA-Z0-9._-]*`

var (
	specPattern = regexp.MustCompile(`^(` + packageName + `)(?:@([a-zA-Z0-9~^*][a-zA-Z0-9._+*~^-]*))?$`)
	depName     = regexp.MustCompile(`^` + packageName + `$`)
	depVersion  = regexp.MustCompile(`^[a-zA-Z0-9~^*<>= ][a-zA-Z0-9._+*~^<>= |-]*$`)
)

func npm(ctx context.Context, work string, args ...string) ([]byte, error) {
	node, err := exec.LookPath("node")
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "npm", append([]string{"--prefix", work}, args...)...)
	cmd.Dir = work
	cmd.Env = []string{
		"PATH=" + filepath.Dir(node), "HOME=" + work, "TMPDIR=" + work,
		"npm_config_userconfig=" + os.DevNull, "npm_config_globalconfig=" + filepath.Join(work, "globalrc"),
		"npm_config_prefix=" + work, "npm_config_cache=" + filepath.Join(work, "cache"),
		"npm_config_registry=https://registry.npmjs.org/", "npm_config_update_notifier=false",
		"npm_config_git=" + os.DevNull, "npm_config_fetch_retries=1",
	}
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("npm %s: %w", args[0], errors.Join(ctx.Err(), err))
	}
	return output, nil
}

func archiveVersion(version string) bool {
	lower := strings.ToLower(strings.TrimSpace(version))
	return strings.HasSuffix(lower, ".tgz") || strings.HasSuffix(lower, ".tar.gz")
}

func pack(ctx context.Context, work, plugin, spec string) error {
	parts := specPattern.FindStringSubmatch(spec)
	if parts == nil || archiveVersion(parts[2]) {
		return reason("invalid npm package spec")
	}
	if parts[2] == "" {
		return fetchPackage(ctx, work, plugin, spec+"@latest")
	}
	return fetchPackage(ctx, work, plugin, spec)
}

func fetchPackage(ctx context.Context, work, plugin, spec string) error {
	if _, err := npm(ctx, work, "pack", "--ignore-scripts", "--workspaces=false", "--", spec); err != nil {
		return errors.Join(err, reason("cannot fetch npm package, check package name and npm installation"))
	}
	entries, err := os.ReadDir(work)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".tgz") {
			continue
		}
		f, err := os.Open(filepath.Join(work, entry.Name()))
		if err != nil {
			return err
		}
		return errors.Join(unpack(plugin, "", f), f.Close())
	}
	return errors.New("npm pack returned no archive")
}

const piName = "@earendil-works/pi-coding-agent"

func install(ctx context.Context, work, plugin string, pkg manifest, pi bool) error {
	for _, deps := range []map[string]string{pkg.Dependencies, pkg.Optional, pkg.Peers} {
		for name, version := range deps {
			if !depName.MatchString(name) || !depVersion.MatchString(version) || archiveVersion(version) {
				return reason("dependencies must use npm registry versions")
			}
		}
	}
	if !pi && len(pkg.Dependencies)+len(pkg.Optional)+len(pkg.Peers) == 0 {
		return nil
	}
	if err := writeJSON(filepath.Join(work, "package.json"), runtimeManifest(pkg, pi)); err != nil {
		return err
	}
	if err := registryOnly(ctx, work); err != nil {
		return err
	}
	_, err := npm(ctx, work, "install", "--ignore-scripts", "--no-audit", "--no-fund", "--no-bin-links", "--no-package-lock", "--workspaces=false", "--allow-directory=none", "--allow-file=none", "--allow-git=none", "--allow-remote=none")
	if err != nil {
		return err
	}
	return os.Rename(filepath.Join(work, "node_modules"), filepath.Join(plugin, "node_modules"))
}

func runtimeManifest(pkg manifest, pi bool) manifest {
	if !pi {
		return manifest{Dependencies: pkg.Dependencies, Optional: pkg.Optional, Peers: pkg.Peers}
	}
	pinned := map[string]string{}
	maps.Copy(pinned, pkg.Dependencies)
	pinned[piName] = "1.10.0"
	optional := maps.Clone(pkg.Optional)
	delete(optional, piName)
	return manifest{Dependencies: pinned, Optional: optional, Peers: pkg.Peers}
}

func registryOnly(ctx context.Context, work string) error {
	output, err := npm(ctx, work, "config", "list", "--long", "--json")
	if err != nil {
		return err
	}
	var config map[string]json.RawMessage
	if err := json.Unmarshal(output, &config); err != nil {
		return err
	}
	for _, key := range []string{"allow-directory", "allow-file", "allow-git", "allow-remote"} {
		if _, ok := config[key]; !ok {
			return reason("installing dependencies requires npm with allow-directory, allow-file, allow-git and allow-remote support")
		}
	}
	return nil
}
