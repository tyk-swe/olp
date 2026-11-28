package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/tyk-swe/olp/internal/connectors"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/plugin/abi"
)

// An Installed plugin is one Usable admits, with its code.
type Installed struct {
	Manifest abi.Manifest
	// Module is a confined plugin's WebAssembly module.
	Module []byte
	// Executable names an unconfined plugin's executable in the unconfined
	// plugin directory.
	Executable string
}

// Usable returns an installed plugin that may be used: a confined plugin
// whose declared origins an owner approved or, where the deployment enables
// the unconfined tier, an unconfined plugin an owner permitted. unconfined is
// the tier, or nil. Everything that runs a plugin obtains it here, and
// everything that pins one obtains its profile from Profile.
func Usable(ctx context.Context, q database.Queryer, unconfined *Unconfined, digest string) (Installed, error) {
	return usable(ctx, q, unconfined, digest, true)
}

// Profile returns the profile id that a usable plugin declares, for a
// provider to pin with the plugin's digest.
func Profile(ctx context.Context, q database.Queryer, unconfined *Unconfined, digest, id string) (*connectors.PluginProfile, error) {
	installed, err := usable(ctx, q, unconfined, digest, false)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(installed.Manifest.Profiles, func(p abi.Profile) bool { return p.ID == id }) {
		return nil, refuse(CodeProfileUnknown, "The plugin declares no profile with this ID.")
	}
	return pluginProfile(digest, installed.Manifest, installed.Executable != "", id)
}

// Profiles returns the profiles of every usable plugin, which providers may
// pin, newest build of each plugin first.
func Profiles(ctx context.Context, q database.Queryer, unconfined *Unconfined) ([]connectors.Profile, error) {
	rows, err := q.Query(ctx, "SELECT digest, manifest, executable IS NOT NULL FROM olp.plugins WHERE approved_at IS NOT NULL AND ($1 OR executable IS NULL) ORDER BY manifest->>'name', installed_at DESC, digest", unconfined != nil)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	profiles := []connectors.Profile{}
	for rows.Next() {
		var digest string
		var manifest abi.Manifest
		var isUnconfined bool
		if err = rows.Scan(&digest, &manifest, &isUnconfined); err != nil {
			return nil, err
		}
		for _, declared := range manifest.Profiles {
			profile, err := pluginProfile(digest, manifest, isUnconfined, declared.ID)
			if err != nil {
				return nil, err
			}
			profiles = append(profiles, profile.Profile())
		}
	}
	return profiles, rows.Err()
}

func pluginProfile(digest string, manifest abi.Manifest, unconfined bool, id string) (*connectors.PluginProfile, error) {
	if unconfined {
		return connectors.NewUnconfinedPluginProfile(digest, manifest, id)
	}
	return connectors.NewPluginProfile(digest, manifest, id)
}

// usable reads a plugin that Usable admits, with a confined plugin's module
// only when withModule is set.
func usable(ctx context.Context, q database.Queryer, unconfined *Unconfined, digest string, withModule bool) (Installed, error) {
	var installed Installed
	var manifest []byte
	var approved bool
	var executable *string
	err := q.QueryRow(ctx, "SELECT manifest, approved_at IS NOT NULL, executable, CASE WHEN $2 THEN module END FROM olp.plugins WHERE digest=$1", digest, withModule).
		Scan(&manifest, &approved, &executable, &installed.Module)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return installed, refuse(CodeNotInstalled, "No plugin with this digest is installed.")
	case err != nil:
		return installed, err
	case executable != nil && unconfined == nil:
		return installed, refuse(CodeUnconfinedDisabled, "The plugin is unconfined, and this deployment does not enable unconfined plugins.")
	case !approved:
		return installed, refuse(CodeNotApproved, "An owner has not approved the origins this plugin declares.")
	}
	if executable != nil {
		installed.Executable = *executable
	}
	return installed, json.Unmarshal(manifest, &installed.Manifest)
}
