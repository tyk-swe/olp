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

type Installed struct {
	Manifest abi.Manifest
	Module   []byte
}

func Usable(ctx context.Context, q database.Queryer, digest string) (Installed, error) {
	return usable(ctx, q, digest, true)
}

func Profile(ctx context.Context, q database.Queryer, digest, id string) (*connectors.PluginProfile, error) {
	installed, err := usable(ctx, q, digest, false)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(installed.Manifest.Profiles, func(p abi.Profile) bool { return p.ID == id }) {
		return nil, refuse(CodeProfileUnknown, "The plugin declares no profile with this ID.")
	}
	return connectors.NewPluginProfile(digest, installed.Manifest, id)
}

func Profiles(ctx context.Context, q database.Queryer) ([]connectors.Profile, error) {
	rows, err := q.Query(ctx, "SELECT digest, manifest FROM olp.plugins WHERE approved_at IS NOT NULL AND abi_version=$1 ORDER BY manifest->>'name', installed_at DESC, digest", abi.Version)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	profiles := []connectors.Profile{}
	for rows.Next() {
		var digest string
		var manifest abi.Manifest
		if err = rows.Scan(&digest, &manifest); err != nil {
			return nil, err
		}
		for _, declared := range manifest.Profiles {
			profile, err := connectors.NewPluginProfile(digest, manifest, declared.ID)
			if err != nil {
				return nil, err
			}
			profiles = append(profiles, profile.Profile())
		}
	}
	return profiles, rows.Err()
}

func usable(ctx context.Context, q database.Queryer, digest string, withModule bool) (Installed, error) {
	var installed Installed
	var manifest []byte
	var approved bool
	var version int32
	err := q.QueryRow(ctx, "SELECT manifest, abi_version, approved_at IS NOT NULL, CASE WHEN $2 THEN module END FROM olp.plugins WHERE digest=$1", digest, withModule).
		Scan(&manifest, &version, &approved, &installed.Module)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return installed, refuse(CodeNotInstalled, "No plugin with this digest is installed.")
	case err != nil:
		return installed, err
	case version != abi.Version:
		return installed, unsupportedABI(version)
	case !approved:
		return installed, refuse(CodeNotApproved, "An owner has not approved the origins this plugin declares.")
	}
	return installed, json.Unmarshal(manifest, &installed.Manifest)
}
