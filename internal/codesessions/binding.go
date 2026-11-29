package codesessions

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/codemode"
	"github.com/tyk-swe/olp/internal/codemode/codeadapter"
	"github.com/tyk-swe/olp/internal/domain/ids"
)

func (s *Store) bind(ctx context.Context, tx pgx.Tx, in Admission) (codemode.Binding, *codeSelection, error) {
	identity := in.Operation.Identity
	existing, err := codeConversation(ctx, tx, in, identity.Conversation)
	if err == nil {
		return bindExisting(ctx, tx, identity, existing)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return existing, nil, err
	}
	id := ids.New()
	b := codemode.Binding{ID: id, RootID: id, ProjectID: in.Route.ProjectID, RouteID: in.Route.ID, APIKeyID: in.APIKeyID, Conversation: identity.Conversation}
	var root *codeSelection
	if identity.Parent != "" {
		b, err = bindChild(ctx, tx, in, b)
	} else {
		b, root, err = bindRoot(ctx, tx, in, b)
	}
	if err != nil {
		return b, nil, err
	}
	err = tx.QueryRow(ctx, `INSERT INTO olp.code_bindings(id,project_id,route_id,api_key_id,conversation,parent_id,root_id,account_id,principal,socket_bound)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) RETURNING created_at`, b.ID, b.ProjectID, b.RouteID, b.APIKeyID, b.Conversation, b.ParentID, b.RootID, b.AccountID, b.Principal, in.Operation.Name == "connect" || in.Operation.Name == "connect_model").Scan(&b.CreatedAt)
	return b, root, err
}

func bindExisting(ctx context.Context, tx pgx.Tx, identity codemode.Identity, b codemode.Binding) (codemode.Binding, *codeSelection, error) {
	if err := liveCodeTree(ctx, tx, b); err != nil {
		return b, nil, err
	}
	if identity.Parent != "" {
		var parent string
		if err := tx.QueryRow(ctx, `SELECT conversation FROM olp.code_bindings WHERE id=$1`, b.ParentID).Scan(&parent); err != nil || parent != identity.Parent {
			return b, nil, codemode.Refuse(409, "code_parent_conflict")
		}
	}
	return b, nil, nil
}

func bindChild(ctx context.Context, tx pgx.Tx, in Admission, b codemode.Binding) (codemode.Binding, error) {
	parent, err := codeConversation(ctx, tx, in, in.Operation.Identity.Parent)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, codemode.Refuse(409, "code_parent_unresolved")
	}
	if err != nil {
		return b, err
	}
	if err = liveCodeTree(ctx, tx, parent); err != nil {
		return b, err
	}
	b.ParentID = &parent.ID
	b.RootID = parent.RootID
	b.AccountID = parent.AccountID
	b.Principal = parent.Principal
	return b, nil
}

func bindRoot(ctx context.Context, tx pgx.Tx, in Admission, b codemode.Binding) (codemode.Binding, *codeSelection, error) {
	selection, err := codeAccount(ctx, tx, in, "", "", nil)
	if err != nil {
		return b, nil, connectionModelHintError(ctx, tx, in, selection, err)
	}
	b.AccountID = selection.account.ID
	b.Principal = selection.account.Principal
	return b, &selection, nil
}

func connectionModelHintError(ctx context.Context, tx pgx.Tx, in Admission, selection codeSelection, err error) error {
	refusal, ok := errors.AsType[*codemode.Refusal](err)
	if !ok || refusal.Code != "code_account_unavailable" || in.Operation.Name != "connect" || len(in.Route.Models) <= 1 {
		return err
	}
	type hintResult struct {
		selection codeSelection
		err       error
	}
	hints := slices.Collect(func(yield func(hintResult) bool) {
		for _, model := range in.Route.Models {
			hinted := in.withOperation(codemode.Operation{Name: "connect_model", Model: model, Identity: in.Operation.Identity})
			candidate, hintErr := codeAccount(ctx, tx, hinted, "", "", nil)
			if !yield(hintResult{selection: candidate, err: hintErr}) || hintErr == nil {
				return
			}
			if _, ok := errors.AsType[*codemode.Refusal](hintErr); !ok {
				return
			}
		}
	})
	for _, hint := range hints {
		if hint.err == nil {
			return codemode.Refuse(400, "code_connection_model_required")
		}
		if _, ok := errors.AsType[*codemode.Refusal](hint.err); !ok {
			return hint.err
		}
	}
	if len(selection.candidates) != 0 {
		return err
	}
	deadlines := slices.Collect(func(yield func(*time.Time) bool) {
		for _, hint := range hints {
			if len(hint.selection.candidates) == 0 {
				continue
			}
			hintRefusal, _ := errors.AsType[*codemode.Refusal](hint.err)
			if !yield(hintRefusal.RetryAt) {
				return
			}
		}
	})
	if len(deadlines) == 0 {
		return err
	}
	return &codemode.Refusal{Status: 400, Code: "code_connection_model_required", RetryAt: codemode.EarliestRecovery(time.Now(), deadlines...)}
}

func codeConversation(ctx context.Context, tx pgx.Tx, in Admission, conversation string) (codemode.Binding, error) {
	return scanBinding(tx.QueryRow(ctx, `SELECT `+bindingColumns+` FROM olp.code_bindings b WHERE b.route_id=$1 AND b.api_key_id=$2 AND b.conversation=$3`, in.Route.ID, in.APIKeyID, conversation))
}

// liveCodeTree refuses a binding whose tree is retired, and holds its root
// against retirement until the transaction ends.
func liveCodeTree(ctx context.Context, tx pgx.Tx, b codemode.Binding) error {
	var retired bool
	if err := tx.QueryRow(ctx, `SELECT retired_at IS NOT NULL FROM olp.code_bindings WHERE id=$1 FOR SHARE`, b.RootID).Scan(&retired); err != nil {
		return err
	}
	if retired || b.RetiredAt != nil {
		return codemode.Refuse(410, "code_binding_retired")
	}
	return nil
}

// codePins returns the pins of a conversation tree in the order it made them.
func codePins(ctx context.Context, tx pgx.Tx, root string) ([]codemode.Pin, error) {
	rows, err := tx.Query(ctx, `SELECT model,coalesce(target_model,model),account_id::text,principal,created_at FROM olp.code_pins WHERE root_id=$1 ORDER BY seq`, root)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (codemode.Pin, error) {
		var p codemode.Pin
		err := row.Scan(&p.Model, &p.TargetModel, &p.AccountID, &p.Principal, &p.CreatedAt)
		return p, err
	})
}

// codeTree lists a conversation tree's accounts, its own first and then its
// pins' in the order it made them, with the principal each serves it as.
func codeTree(b codemode.Binding, pins []codemode.Pin) ([]string, map[string]string) {
	tree := []string{b.AccountID}
	principals := map[string]string{b.AccountID: b.Principal}
	for _, p := range pins {
		if _, ok := principals[p.AccountID]; !ok {
			tree = append(tree, p.AccountID)
			principals[p.AccountID] = p.Principal
		}
	}
	return tree, principals
}

// codePin pins an admission's model, which the binding's tree has not served
// yet, to the account that serves it. A tree keeps one account of each
// adapter, so the model goes to the tree's own account when that serves it,
// else to another account the tree uses, else to the first available account
// of an adapter the tree does not use yet. Nothing fails over: a tree account
// that cools refuses a new model it serves as it refuses its pinned ones.
func codePin(ctx context.Context, tx pgx.Tx, in Admission, b codemode.Binding, pins []codemode.Pin) (codemode.Pin, codeSelection, error) {
	tree, principals := codeTree(b, pins)
	selection, err := codeAccount(ctx, tx, in, "", b.RootID, tree)
	if err != nil {
		return codemode.Pin{}, selection, err
	}
	account := selection.account
	pin := codemode.Pin{Model: in.Operation.PublicModel(), TargetModel: in.Operation.Model, AccountID: account.ID, Principal: account.Principal}
	if principal, ok := principals[account.ID]; ok {
		pin.Principal = principal
	}
	err = tx.QueryRow(ctx, `INSERT INTO olp.code_pins(root_id,model,account_id,principal,adapter,target_model)
		SELECT $1,$2,$3,$4,`+codeadapter.SQL("v.connections->($5::text)")+`,$7 FROM olp.code_route_revisions v WHERE v.id=$6 RETURNING created_at`,
		b.RootID, pin.Model, pin.AccountID, pin.Principal, account.ProviderID, in.Route.RevisionID, pin.TargetModel).Scan(&pin.CreatedAt)
	return pin, selection, err
}
