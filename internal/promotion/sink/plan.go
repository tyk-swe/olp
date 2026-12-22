package sink

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/contract"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/export/sinks"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/promotion"
)

const (
	kind   = contract.ConfigurationPlanItemKindSink
	detail = "Export content-free durable facts; queued events and delivery history remain local."
)

func Planner(desired []Sink, names promotion.Names, bindings promotion.Bindings, vault promotion.Vault) promotion.Planner {
	return promotion.Planner{
		Claims: promotion.Map(promotion.Filter(desired, func(s Sink) bool { return s.Signed }), func(s Sink) promotion.Claim {
			return promotion.Claim{Ref: s.ref(), Accept: acceptCredential}
		}),
		Authorize: func(_ context.Context, _ database.Queryer, principal authz.Principal, _ promotion.Directory) error {
			for _, s := range desired {
				if err := principal.Authorize(operation(s.Owner)); err != nil {
					return err
				}
			}
			return nil
		},
		Plan: func(ctx context.Context, q database.Queryer, directory promotion.Directory) ([]promotion.Item, error) {
			return plan(ctx, q, directory, desired, names, bindings, vault)
		},
	}
}

func acceptCredential(credential promotion.Credential) error {
	sealed, ok := credential.(promotion.Sealed)
	if !ok || len(sealed.Secret) < 1 || len(sealed.Secret) > 4096 {
		return problem.Invalid("secret_bindings", "Sink signing credentials require 1–4096 sealed bytes.")
	}
	return nil
}

func operation(owner Owner) authz.Operation {
	switch owner.(type) {
	case Project:
		return authz.Keys
	default:
		return authz.Settings
	}
}

type destination struct {
	stored   map[key]stored
	projects promotion.Directory
	names    promotion.Names
}

func (d destination) placeable(s Sink) bool {
	owner, scoped := s.Owner.(Project)
	if !scoped {
		return true
	}
	_, present := d.projects.ID(owner.Name)
	return present || d.names.Project(owner.Name)
}

func (d destination) fresh(s Sink) bool {
	_, found := d.stored[s.key()]
	return d.placeable(s) && !found
}

func plan(ctx context.Context, q database.Queryer, directory promotion.Directory, desired []Sink, names promotion.Names, bindings promotion.Bindings, vault promotion.Vault) ([]promotion.Item, error) {
	if len(desired) == 0 {
		return nil, nil
	}
	current, err := readStored(ctx, q)
	if err != nil {
		return nil, err
	}
	at := destination{stored: index(current), projects: directory, names: names}
	active := len(current)
	var items []promotion.Item
	for _, s := range desired {
		if at.fresh(s) {
			active++
		}
		batch, err := planSink(ctx, q, s, at, active, sealedBinding(bindings, s), vault)
		if err != nil {
			return nil, err
		}
		items = append(items, batch...)
	}
	return items, nil
}

type binding struct {
	secret string
	bound  bool
}

func sealedBinding(bindings promotion.Bindings, s Sink) binding {
	sealed, ok := bindings[s.ref()].(promotion.Sealed)
	return binding{secret: sealed.Secret, bound: s.Signed && ok}
}

func planSink(ctx context.Context, q database.Queryer, s Sink, at destination, active int, credential binding, vault promotion.Vault) ([]promotion.Item, error) {
	if !at.placeable(s) {
		return []promotion.Item{promotion.Conflict(kind, s.Name, "The owning project is not declared or present at the destination.")}, nil
	}
	current, found := at.stored[s.key()]
	action, err := sinkAction(ctx, q, s, current, found, credential, vault)
	if err != nil {
		return nil, err
	}
	var items []promotion.Item
	if s.Signed && !credential.bound && (!found || current.credential == nil) {
		items = append(items, promotion.Blocker(kind, s.Name, "Supply the destination signing-credential binding."))
	}
	if !found && active > maxSinks {
		items = append(items, promotion.Blocker(kind, s.Name, "The destination would exceed 1024 active sinks."))
	}
	return append(items, promotion.Item{Kind: kind, Key: s.Name, Action: action, Detail: detail}), nil
}

func sinkAction(ctx context.Context, q database.Queryer, s Sink, current stored, found bool, credential binding, vault promotion.Vault) (contract.ConfigurationPlanItemAction, error) {
	if !found {
		return contract.ConfigurationPlanItemActionCreate, nil
	}
	if !same(current.sink, s) {
		return contract.ConfigurationPlanItemActionReplace, nil
	}
	rotation, err := rotate(ctx, q, s, current, credential, vault)
	if err != nil {
		return "", err
	}
	if rotation.needed {
		return contract.ConfigurationPlanItemActionReplace, nil
	}
	return contract.ConfigurationPlanItemActionReuse, nil
}

func same(a, b Sink) bool {
	return a.Name == b.Name && a.Destination == b.Destination && slices.Equal(a.Streams, b.Streams) && a.Enabled == b.Enabled && a.Signed == b.Signed
}

type rotation struct {
	needed bool
	secret *string
}

func rotate(ctx context.Context, q database.Queryer, s Sink, current stored, credential binding, vault promotion.Vault) (rotation, error) {
	if !s.Signed {
		return rotation{needed: current.credential != nil}, nil
	}
	if !credential.bound {
		return rotation{}, nil
	}
	if current.credential == nil {
		return rotation{needed: true, secret: &credential.secret}, nil
	}
	matches, err := sinks.Credentials(vault).Matches(ctx, q, *current.credential, credential.secret)
	if err != nil || matches {
		return rotation{}, err
	}
	return rotation{needed: true, secret: &credential.secret}, nil
}

func Applier(desired []Sink, bindings promotion.Bindings, vault promotion.Vault, directory promotion.Directory) promotion.Applier {
	return promotion.Configure(func(ctx context.Context, tx pgx.Tx, principal authz.Principal) error {
		if len(desired) == 0 {
			return nil
		}
		current, err := readStored(ctx, tx)
		if err != nil {
			return err
		}
		existing := index(current)
		for _, s := range desired {
			if err := applySink(ctx, tx, principal, s, existing, directory, sealedBinding(bindings, s), vault); err != nil {
				return err
			}
		}
		return nil
	})
}

func applySink(ctx context.Context, tx pgx.Tx, principal authz.Principal, s Sink, existing map[key]stored, projects promotion.Directory, credential binding, vault promotion.Vault) error {
	projectID, err := owningProject(s.Owner, projects, principal)
	if err != nil {
		return err
	}
	current, found := existing[s.key()]
	change, rotateErr := rotate(ctx, tx, s, current, credential, vault)
	if rotateErr != nil {
		return rotateErr
	}
	if found && same(current.sink, s) && !change.needed {
		return nil
	}
	id, writeErr := write(ctx, tx, s, projectID, current, found, principal.UserID())
	if writeErr != nil || !change.needed {
		return writeErr
	}
	return sinks.Credentials(vault).Replace(ctx, tx, id, change.secret)
}

func owningProject(owner Owner, projects promotion.Directory, principal authz.Principal) (*string, error) {
	scoped, ok := owner.(Project)
	if !ok {
		return nil, nil
	}
	id, present := projects.ID(scoped.Name)
	if !present {
		return nil, problem.Invalid("sinks.project", "The owning project is not declared or present at the destination.")
	}
	if err := principal.Project(&id, authz.Change); err != nil {
		return nil, err
	}
	return &id, nil
}

func write(ctx context.Context, tx pgx.Tx, s Sink, projectID *string, current stored, found bool, actor string) (string, error) {
	etag := ids.New()
	if found {
		return current.id, sinks.Update(ctx, tx, current.id, s.spec(projectID), etag)
	}
	id := ids.New()
	return id, sinks.Insert(ctx, tx, id, s.spec(projectID), etag, actor)
}
