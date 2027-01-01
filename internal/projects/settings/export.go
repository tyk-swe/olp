package settings

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/usage/reports"
)

type ExportSettingsResponse struct {
	DeniedFields    []string   `json:"denied_fields"`
	AvailableFields []string   `json:"available_fields"`
	ETag            string     `json:"etag,omitempty"`
	UpdatedBy       *string    `json:"updated_by,omitempty"`
	UpdatedAt       *time.Time `json:"updated_at,omitempty"`
}

type updateExportSettingsRequest struct {
	DeniedFields []string `json:"denied_fields"`
}

func (a *API) getExportSettings(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	if err := p.Authorize(authz.Settings); err != nil {
		return httpkit.Reply{}, err
	}
	var raw, etag string
	var updatedBy *string
	var updatedAt time.Time
	err := a.server.Pool.QueryRow(
		r.Context(),
		`SELECT value, etag::text, updated_by::text, updated_at FROM olp.settings WHERE key = $1`,
		reports.ExportDeniedFieldsSettingKey,
	).Scan(&raw, &etag, &updatedBy, &updatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return httpkit.OK(ExportSettingsResponse{
			DeniedFields:    []string{},
			AvailableFields: reports.AllExportFields(),
		}), nil
	}
	if err != nil {
		return httpkit.Reply{}, err
	}
	denied, err := reports.ParseDeniedFieldsSetting(raw)
	if err != nil {
		return httpkit.Reply{}, err
	}
	utcUpdatedAt := updatedAt.UTC()
	return httpkit.Detail(ExportSettingsResponse{
		DeniedFields:    denied,
		AvailableFields: reports.AllExportFields(),
		ETag:            etag,
		UpdatedBy:       updatedBy,
		UpdatedAt:       &utcUpdatedAt,
	}, etag), nil
}

func (a *API) updateExportSettings(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	if err := p.Authorize(authz.Settings); err != nil {
		return httpkit.Reply{}, err
	}
	var input updateExportSettingsRequest
	if err := httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	denied, err := reports.ValidateDeniedFields(input.DeniedFields)
	if err != nil {
		return httpkit.Reply{}, err
	}
	encoded, err := json.Marshal(denied)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return access.Transact(a.server, r, access.Change("settings", reports.ExportDeniedFieldsSettingKey), func(tx pgx.Tx, p authz.Principal) (string, error) {
		if err := p.Authorize(authz.Settings); err != nil {
			return "", err
		}
		var etag string
		err := tx.QueryRow(r.Context(), "SELECT etag::text FROM olp.settings WHERE key = $1 FOR UPDATE", reports.ExportDeniedFieldsSettingKey).Scan(&etag)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		if r.Header.Get("If-Match") != "" {
			if err := httpkit.Match(r, etag); err != nil {
				return "", err
			}
		}
		return etag, nil
	}, func(tx pgx.Tx, p authz.Principal, _ string) (httpkit.Reply, access.Event, error) {
		etag := ids.New()
		var updatedBy *string
		if userID := p.UserID(); userID != "" {
			updatedBy = &userID
		}
		var updatedAt time.Time
		err := tx.QueryRow(
			r.Context(),
			`INSERT INTO olp.settings (key, value, etag, updated_by, updated_at)
			 VALUES ($1, $2, $3, $4, now())
			 ON CONFLICT (key) DO UPDATE
			 SET value = EXCLUDED.value,
			     etag = EXCLUDED.etag,
			     updated_by = EXCLUDED.updated_by,
			     updated_at = now()
			 RETURNING updated_at`,
			reports.ExportDeniedFieldsSettingKey,
			string(encoded),
			etag,
			updatedBy,
		).Scan(&updatedAt)
		if err != nil {
			return httpkit.Reply{}, access.Event{}, err
		}
		utcUpdatedAt := updatedAt.UTC()
		reply := httpkit.Detail(ExportSettingsResponse{
			DeniedFields:    denied,
			AvailableFields: reports.AllExportFields(),
			ETag:            etag,
			UpdatedBy:       updatedBy,
			UpdatedAt:       &utcUpdatedAt,
		}, etag)
		return reply, access.Event{
			Action:   "setting.update",
			Resource: "setting",
			ID:       reports.ExportDeniedFieldsSettingKey,
		}, nil
	})
}
