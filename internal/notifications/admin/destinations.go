package admin

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/notifications"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

type destinationInput struct {
	Name          string                        `json:"name"`
	URL           string                        `json:"url"`
	Type          notifications.DestinationType `json:"type"`
	Configuration json.RawMessage               `json:"configuration"`
	ProjectID     *string                       `json:"project_id"`
	Secret        json.RawMessage               `json:"secret"`
	Enabled       *bool                         `json:"enabled"`
}

type storedDestination struct {
	Name             string                        `json:"name"`
	URL              string                        `json:"url"`
	Type             notifications.DestinationType `json:"type"`
	Configuration    json.RawMessage               `json:"configuration"`
	Enabled          bool                          `json:"enabled"`
	SecretConfigured bool                          `json:"secret_configured"`
}

type secretChange interface{ secretChange() }

type keptSecret struct{}

type newSecret struct{ value []byte }

func (keptSecret) secretChange() {}

func (newSecret) secretChange() {}

type destinationTarget struct {
	notifications.Destination
	name    string
	enabled bool
	secret  secretChange
}

var destinationPatchFields = map[string]bool{"name": true, "url": true, "type": true, "configuration": true, "enabled": true, "secret": true}

func destinationSecret(typ notifications.DestinationType, raw json.RawMessage) (secretChange, error) {
	if len(raw) == 0 {
		return keptSecret{}, nil
	}
	if string(raw) == "null" {
		return newSecret{}, nil
	}
	if typ == notifications.DestinationTypeWebhook {
		var secret string
		if err := json.Unmarshal(raw, &secret); err != nil {
			return nil, problem.Invalid("secret", "Use a signing secret string or null.")
		}
		if secret == "" || len(secret) > signingSecretLimit {
			return nil, problem.Invalid("secret", "Use a signing secret of 1–1024 bytes.")
		}
		return newSecret{[]byte(secret)}, nil
	}
	if len(raw) > secretObjectLimit {
		return nil, problem.Invalid("secret", "The secret object is too large.")
	}
	return newSecret{raw}, nil
}

func parseDestination(input destinationInput) (destinationTarget, error) {
	if err := problem.ValidateText("name", input.Name, nameLimit); err != nil {
		return destinationTarget{}, err
	}
	configuration, err := notifications.DestinationConfiguration(input.Configuration)
	if err != nil {
		return destinationTarget{}, err
	}
	typ := cmp.Or(input.Type, notifications.DestinationTypeWebhook)
	secret, err := destinationSecret(typ, input.Secret)
	if err != nil {
		return destinationTarget{}, err
	}
	return destinationTarget{
		Destination: notifications.Destination{Type: typ, URL: strings.TrimSpace(input.URL), Configuration: configuration},
		name:        strings.TrimSpace(input.Name),
		enabled:     input.Enabled == nil || *input.Enabled,
		secret:      secret,
	}, nil
}

func (s *API) createNotificationDestination(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	var input destinationInput
	if err := httpkit.Decode(r, &input); err != nil {
		return httpkit.Reply{}, err
	}
	return create(s, r, destinations, creation[destinationTarget]{plan: access.Named(destinations.table, input.ProjectID, input.Name), projectID: input.ProjectID, fingerprint: input,
		parse: func(*string) (destinationTarget, error) {
			target, err := parseDestination(input)
			if err != nil {
				return destinationTarget{}, err
			}
			if err := s.checkCreated(target); err != nil {
				return destinationTarget{}, err
			}
			return target, nil
		},
		insert: func(tx pgx.Tx, p authz.Principal, projectID *string, target destinationTarget, id, etag string) error {
			if _, err := tx.Exec(r.Context(), createChannelDestinationSQL,
				id, target.name, target.URL, projectID, etag, p.UserID(), target.enabled, target.Type, target.Configuration); err != nil {
				return err
			}
			return s.storeSecretChange(r.Context(), tx, id, target.secret)
		}})
}

func (s *API) updateNotificationDestination(r *http.Request, _ authz.Principal) (httpkit.Reply, error) {
	patch, err := decodePatch(r, "destination", "Unknown destination field.", destinationPatchFields)
	if err != nil {
		return httpkit.Reply{}, err
	}
	return s.update(r, destinations, nil, func(tx pgx.Tx, row document, etag string) error {
		var current storedDestination
		if err := json.Unmarshal(row.body, &current); err != nil {
			return err
		}
		target, err := patchDestination(current, patch)
		if err != nil {
			return err
		}
		if _, replaced := target.secret.(newSecret); !replaced && current.SecretConfigured && target.URL != current.URL {
			return problem.Invalid("secret", "Changing the destination URL requires a replacement secret or null.")
		}
		secret, err := s.effectiveSecret(r.Context(), tx, row.id, current, target.secret)
		if err != nil {
			return err
		}
		if err := s.checkPatched(target, secret); err != nil {
			return err
		}
		if _, err := tx.Exec(r.Context(), updateChannelDestinationSQL,
			row.id, target.name, target.URL, target.enabled, etag, target.Type, target.Configuration); err != nil {
			return err
		}
		return s.storeSecretChange(r.Context(), tx, row.id, target.secret)
	})
}

func patchDestination(current storedDestination, patch map[string]json.RawMessage) (destinationTarget, error) {
	name, err := patched(patch, "name", current.Name, "Use a non-empty destination name.")
	if err != nil {
		return destinationTarget{}, err
	}
	if err := problem.ValidateText("name", name, nameLimit); err != nil {
		return destinationTarget{}, err
	}
	url, err := patched(patch, "url", current.URL, "Use a valid destination URL.")
	if err != nil {
		return destinationTarget{}, err
	}
	if raw, present := patch["type"]; present && !sameType(raw, current.Type) {
		return destinationTarget{}, problem.Invalid("type", "The destination type cannot be changed.")
	}
	configuration, err := patchedConfiguration(patch, current.Configuration)
	if err != nil {
		return destinationTarget{}, err
	}
	enabled, err := patched(patch, "enabled", current.Enabled, "Use true or false.")
	if err != nil {
		return destinationTarget{}, err
	}
	secret, err := destinationSecret(current.Type, patch["secret"])
	if err != nil {
		return destinationTarget{}, err
	}
	return destinationTarget{
		Destination: notifications.Destination{Type: current.Type, URL: strings.TrimSpace(url), Configuration: configuration},
		name:        strings.TrimSpace(name),
		enabled:     enabled,
		secret:      secret,
	}, nil
}

func patched[T any](patch map[string]json.RawMessage, field string, stored T, message string) (T, error) {
	raw, present := patch[field]
	if !present || string(raw) == "null" {
		return stored, nil
	}
	var value T
	if err := json.Unmarshal(raw, &value); err != nil {
		return stored, problem.Invalid(field, message)
	}
	return value, nil
}

func sameType(raw json.RawMessage, current notifications.DestinationType) bool {
	var typ notifications.DestinationType
	return json.Unmarshal(raw, &typ) == nil && typ == current
}

func patchedConfiguration(patch map[string]json.RawMessage, stored json.RawMessage) (json.RawMessage, error) {
	raw, present := patch["configuration"]
	if !present {
		return stored, nil
	}
	return notifications.DestinationConfiguration(raw)
}

func (s *API) checkCreated(target destinationTarget) error {
	if replaced, ok := target.secret.(newSecret); ok && len(replaced.value) != 0 {
		return target.Destination.ValidateBinding(&s.egress, replaced.value)
	}
	return target.Destination.ValidateEndpoint(&s.egress, target.enabled)
}

func (s *API) checkPatched(target destinationTarget, secret []byte) error {
	_, replaced := target.secret.(newSecret)
	switch {
	case len(secret) != 0:
		return target.Destination.ValidateBinding(&s.egress, secret)
	case replaced || target.Type.RequiresSecret():
		return target.Destination.ValidateEndpoint(&s.egress, target.enabled)
	default:
		return target.Destination.ValidateBinding(&s.egress, nil)
	}
}

func (s *API) effectiveSecret(ctx context.Context, tx pgx.Tx, id string, current storedDestination, change secretChange) ([]byte, error) {
	if replaced, ok := change.(newSecret); ok {
		return replaced.value, nil
	}
	if !current.SecretConfigured {
		return nil, nil
	}
	var secretID *string
	if err := tx.QueryRow(ctx, readDestinationSecretSQL, id).Scan(&secretID); err != nil || secretID == nil {
		return nil, err
	}
	return s.secrets.Keys.Read(ctx, tx, s.secrets.Installation, *secretID, secrets.NotificationSecret)
}

const (
	signingSecretLimit = 1024
	secretObjectLimit  = 16384
)

var destinations = resource{
	table:     "notification_destinations",
	parameter: "notification_destination_id", kind: "notification_destination", path: "/api/v1/notifications/destinations/",
	documentsSQL: destinationDocumentsSQL, lockSQL: lockDestinationSQL, remove: removeDestination,
}

func removeDestination(ctx context.Context, tx pgx.Tx, id string) error {
	var secretID *string
	if err := tx.QueryRow(ctx, deleteDestinationSQL, id).Scan(&secretID); err != nil || secretID == nil {
		return err
	}
	return secrets.Delete(ctx, tx, secrets.NotificationSecret, *secretID)
}

func (s *API) storeSecretChange(ctx context.Context, tx pgx.Tx, id string, change secretChange) error {
	replaced, ok := change.(newSecret)
	if !ok {
		return nil
	}
	secretID, err := s.storeSecret(ctx, tx, replaced.value)
	if err != nil {
		return err
	}
	var previous *string
	if err := tx.QueryRow(ctx, readDestinationSecretSQL, id).Scan(&previous); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "UPDATE olp.notification_destinations SET secret_id=$2 WHERE id=$1", id, secretID); err != nil {
		return err
	}
	if previous == nil {
		return nil
	}
	return secrets.Delete(ctx, tx, secrets.NotificationSecret, *previous)
}

func (s *API) storeSecret(ctx context.Context, tx pgx.Tx, secret []byte) (*string, error) {
	if secret == nil {
		return nil, nil
	}
	id := ids.New()
	if err := s.secrets.Keys.Store(ctx, tx, s.secrets.Installation, id, secrets.NotificationSecret, secret, nil); err != nil {
		return nil, err
	}
	return &id, nil
}

type notificationDestinationListItem struct {
	Configuration    json.RawMessage `json:"configuration"`
	CreatedAt        string          `json:"created_at"`
	CreatedBy        string          `json:"created_by"`
	CreatedByEmail   string          `json:"created_by_email"`
	Enabled          bool            `json:"enabled"`
	ETag             string          `json:"etag"`
	ID               string          `json:"id"`
	Name             string          `json:"name"`
	ProjectID        *string         `json:"project_id"`
	ProjectName      *string         `json:"project_name"`
	SecretConfigured bool            `json:"secret_configured"`
	Type             string          `json:"type"`
	UpdatedAt        string          `json:"updated_at"`
	URL              string          `json:"url"`
}

func (s *API) listDestinations(r *http.Request, p authz.Principal) (httpkit.Reply, error) {
	return listNotifications(r, s.access.Pool, p, destinationListSQL, func(item notificationDestinationListItem) string { return item.ID })
}

const destinationListSQL = `SELECT d.configuration,to_json(d.created_at)#>>'{}',d.created_by::text,
	u.email,d.enabled,d.etag::text,
	d.id::text,d.name,d.project_id::text,
	p.name,d.secret_id IS NOT NULL,d.type,
	to_json(d.updated_at)#>>'{}',d.url` + destinationFrom + ` WHERE d.id<$1 AND ($2 OR d.project_id=ANY($3::uuid[])) ORDER BY d.id DESC LIMIT $4`

const destinationDocumentsSQL = `SELECT d.id,d.project_id,d.etag,jsonb_build_object(
	'id',d.id,'name',d.name,'url',d.url,'type',d.type,'configuration',d.configuration,'secret_configured',d.secret_id IS NOT NULL,
	'project_id',d.project_id,'project_name',p.name,'enabled',d.enabled,'etag',d.etag,
	'created_by',d.created_by,'created_by_email',u.email,'created_at',d.created_at,'updated_at',d.updated_at) AS document
` + destinationFrom

const destinationFrom = ` FROM olp.notification_destinations d
 JOIN olp.users u ON u.id=d.created_by
 LEFT JOIN olp.projects p ON p.id=d.project_id`

const lockDestinationSQL = `SELECT etag::text,project_id::text FROM olp.notification_destinations WHERE id=$1 FOR UPDATE`

const createChannelDestinationSQL = `INSERT INTO olp.notification_destinations(id,name,url,project_id,etag,created_by,enabled,type,configuration)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9)`

const updateChannelDestinationSQL = `UPDATE olp.notification_destinations SET name=$2,url=$3,enabled=$4,etag=$5,type=$6,configuration=$7,updated_at=now() WHERE id=$1`

const readDestinationSecretSQL = `SELECT secret_id::text FROM olp.notification_destinations WHERE id=$1`

const deleteDestinationSQL = `DELETE FROM olp.notification_destinations WHERE id=$1 RETURNING secret_id::text`
