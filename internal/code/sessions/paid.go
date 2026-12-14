package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/domain/ids"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/limits"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/providers/grants"
	"github.com/tyk-swe/olp/internal/routing"
)

type PaidAdmission struct {
	Fallback bool
	Admission
	Authority keyauthority.Authority
	Provider  routing.Provider
	Slot      routing.Slot
}

type PaidPermit struct {
	Authority keyauthority.Authority
	Attempt   code.Attempt
	BindingID string
	RootID    string
}

type paidCodeBinding struct {
	ID                 string
	ParentID           *string
	RootID             string
	Model              string
	PublicModel        string
	ProviderID         string
	SlotID             string
	RunnerID           string
	CredentialID       string
	SubscriptionRootID *string
}

func (in PaidAdmission) runnerID() string {
	return in.Route.PaidTarget(in.Operation.Model, in.Fallback).RunnerID
}

func (b paidCodeBinding) matches(in PaidAdmission) bool {
	return b.Model == in.Operation.Model && b.ProviderID == in.Provider.ID && b.SlotID == in.Slot.ID &&
		b.CredentialID == *in.Slot.CredentialID && b.RunnerID == in.runnerID()
}

func (s *Store) AdmitPaid(ctx context.Context, in PaidAdmission) (PaidPermit, error) {
	if err := validateCodeAdmission(in.Admission); err != nil {
		return PaidPermit{}, err
	}
	if !in.Route.PaidParticipation {
		return PaidPermit{}, code.Refuse(403, "code_paid_participation_disabled")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return PaidPermit{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockCodeAdmission(ctx, tx, in.Admission, database.Root("providers", in.Provider.ID, database.Shared)); err != nil {
		return PaidPermit{}, err
	}
	authority := in.Authority
	current, authorityErr := codeAuthorityDocument(ctx, tx, in.Admission, &authority, codePaidInference)
	if authorityErr != nil {
		return PaidPermit{}, authorityErr
	}
	if !authority.AllowsAttribution(in.Attribution) {
		return PaidPermit{}, code.Refuse(409, "code_attribution_changed")
	}
	target := current.PaidTarget(in.Operation.Model, in.Fallback)
	frozen := in.Route.PaidTarget(in.Operation.Model, in.Fallback)
	if in.Fallback && current.InitialRecoveryAttempts < 1 {
		return PaidPermit{}, code.Refuse(409, "code_recovery_policy_changed")
	}
	if !current.PaidParticipation || target.ProviderID == "" || frozen.ProviderID == "" || target != frozen || target.ProviderID != in.Provider.ID || target.SlotID != in.Slot.ID || in.Slot.CredentialID == nil || in.Slot.CredentialVersion == nil {
		return PaidPermit{}, code.Refuse(403, "code_paid_target_denied")
	}
	if err := paidCodeTarget(ctx, tx, in, true); err != nil {
		return PaidPermit{}, err
	}
	binding, err := paidCodeBind(ctx, tx, in, current)
	if err != nil {
		return PaidPermit{}, err
	}
	attempt := code.Attempt{ID: ids.New(), ProjectID: in.Route.ProjectID, RouteID: in.Route.ID, RouteRevisionID: in.Route.RevisionID, APIKeyID: in.APIKeyID, Attribution: in.Attribution, EndUserDigest: in.EndUserDigest, Operation: in.Operation.Name, Model: in.Operation.Model, State: "prepared"}
	if _, err := tx.Exec(ctx, `INSERT INTO olp.code_attempts(id,project_id,route_id,route_revision_id,api_key_id,paid_binding_id,paid_provider_id,paid_slot_id,requested_model,operation,model,state,reserved_tokens,end_user_digest,attribution,paid_cost_owners,recovery_from)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,'prepared',0,$12,$13,$14,$15)`, attempt.ID, in.Route.ProjectID, in.Route.ID, in.Route.RevisionID, in.APIKeyID, binding.ID, target.ProviderID, target.SlotID, in.Operation.PublicModel(), in.Operation.Name, in.Operation.Model, in.EndUserDigest, attribution.JSON(in.Attribution), paidCodeOwners(authority, in), codeRecoveryFrom(in.Recovery)); err != nil {
		return PaidPermit{}, err
	}
	if err := reserveCodeTokens(ctx, tx, attempt, in.Bound); err != nil {
		return PaidPermit{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return PaidPermit{}, err
	}
	return PaidPermit{Authority: authority, Attempt: attempt, BindingID: binding.ID, RootID: binding.RootID}, nil
}

func paidCodeOwners(authority keyauthority.Authority, in PaidAdmission) []string {
	return slices.Collect(func(yield func(string) bool) {
		for _, id := range []string{authority.ID, in.Route.ID, in.Provider.ID, in.Slot.ID, limits.KeyRouteBudgetID(authority.ID, in.Route.Slug), limits.AggregateBudgetID("project", in.Route.ProjectID)} {
			if !yield(id) {
				return
			}
		}
		if authority.BudgetGroup.ID != nil {
			if !yield(*authority.BudgetGroup.ID) {
				return
			}
		}
		if authority.InstallationID != "" {
			if !yield(limits.AggregateBudgetID("installation", authority.InstallationID)) {
				return
			}
		}
		if authority.OrganizationID != nil {
			if !yield(limits.AggregateBudgetID("organization", *authority.OrganizationID)) {
				return
			}
		}
		for key, value := range in.Attribution {
			if !yield(limits.AttributionBudgetID(in.Route.ProjectID, key, value)) {
				return
			}
		}
		if in.EndUserDigest != "" {
			for _, id := range []string{limits.EndUserKeyID(authority.ID, in.EndUserDigest), limits.EndUserProjectID(in.Route.ProjectID, in.EndUserDigest)} {
				if !yield(id) {
					return
				}
			}
		}
	})
}

func paidCodeBind(ctx context.Context, tx pgx.Tx, in PaidAdmission, current code.Route) (paidCodeBinding, error) {
	requested := in.Operation.Identity
	binding, bindingErr := paidCodeConversation(ctx, tx, in, requested.Conversation)
	if bindingErr != nil && !errors.Is(bindingErr, pgx.ErrNoRows) {
		return binding, bindingErr
	}
	modelBound := bindingErr == nil && binding.PublicModel == in.Operation.PublicModel()
	var referenceConversation, referenceRoot string
	if in.PreviousResponse != "" {
		err := tx.QueryRow(ctx, `SELECT b.conversation,b.root_id::text FROM olp.code_paid_references r JOIN olp.code_paid_bindings b ON b.id=r.binding_id JOIN olp.code_paid_bindings root ON root.id=b.root_id WHERE r.route_id=$1 AND r.api_key_id=$2 AND r.external_id=$3 AND NOT r.ambiguous AND b.model=$4 AND b.provider_id=$5 AND b.slot_id=$6 AND b.credential_id=$7 AND b.runner_id IS NOT DISTINCT FROM nullif($8,'')::uuid AND root.retired_at IS NULL`, in.Route.ID, in.APIKeyID, in.PreviousResponse, in.Operation.PublicModel(), in.Provider.ID, in.Slot.ID, *in.Slot.CredentialID, in.runnerID()).Scan(&referenceConversation, &referenceRoot)
		if errors.Is(err, pgx.ErrNoRows) {
			return binding, code.Refuse(409, "code_response_account_conflict")
		}
		if err != nil {
			return binding, err
		}
		if referenceConversation != requested.Conversation && (requested.Generic() || (code.Identity{Conversation: referenceConversation}).Generic()) {
			return binding, code.Refuse(409, "code_response_account_conflict")
		}
		if bindingErr == nil && binding.RootID != referenceRoot {
			return binding, code.Refuse(409, "code_response_account_conflict")
		}
	}
	identity := func() code.Identity {
		if bindingErr == nil || requested.Parent != "" || referenceConversation == "" || referenceConversation == requested.Conversation {
			return requested
		}
		return code.Identity{Conversation: requested.Conversation, Parent: referenceConversation}
	}()
	var subscription bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM olp.code_bindings b JOIN olp.code_pins p ON p.root_id=b.root_id WHERE b.route_id=$1 AND b.api_key_id=$2 AND b.conversation=$3 AND p.model=$4)`, in.Route.ID, in.APIKeyID, identity.Conversation, in.Operation.PublicModel()).Scan(&subscription); err != nil {
		return paidCodeBinding{}, err
	}
	source, sourceErr := func() (*string, error) {
		if !subscription {
			if in.Fallback && !modelBound && identity.Parent == "" {
				return nil, codePaidInitialFallback(ctx, tx, in, current)
			}
			return nil, nil
		}
		if !in.Fallback {
			return nil, code.Refuse(409, "code_paid_target_conflict")
		}
		if bindingErr == nil && binding.SubscriptionRootID != nil {
			return binding.SubscriptionRootID, nil
		}
		owner, err := codeRecoverySource(ctx, tx, in.Admission)
		if err != nil {
			return nil, err
		}
		pins, err := codePins(ctx, tx, owner.root)
		if err != nil {
			return nil, err
		}
		operations, err := in.Route.RecoveryModels(in.Operation, pins)
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(operations, func(operation code.Operation) bool { return operation.Model == in.Operation.Model }) {
			return nil, code.Refuse(409, "code_recovery_unsafe")
		}
		return &owner.root, liveCodeTree(ctx, tx, code.Binding{RootID: owner.root})
	}()
	if sourceErr != nil {
		return paidCodeBinding{}, sourceErr
	}
	if in.Recovery != nil && source == nil {
		return paidCodeBinding{}, code.Refuse(409, "code_recovery_unsafe")
	}
	if bindingErr == nil {
		if modelBound && !binding.matches(in) {
			return binding, code.Refuse(409, "code_paid_target_conflict")
		}
		if identity.Parent != "" {
			var parent string
			if err := tx.QueryRow(ctx, `SELECT conversation FROM olp.code_paid_bindings WHERE id=$1`, binding.ParentID).Scan(&parent); err != nil || parent != identity.Parent {
				return binding, code.Refuse(409, "code_parent_conflict")
			}
		}
		if modelBound {
			return binding, nil
		}
	}
	return insertPaidCodeBinding(ctx, tx, in, binding, bindingErr == nil, identity, referenceRoot, source)
}

func paidCodeConversation(ctx context.Context, tx pgx.Tx, in PaidAdmission, conversation string) (paidCodeBinding, error) {
	var binding paidCodeBinding
	var retired bool
	err := tx.QueryRow(ctx, `SELECT b.id::text,b.parent_id::text,b.root_id::text,b.selected_model,b.provider_id::text,b.slot_id::text,b.credential_id::text,coalesce(b.runner_id::text,''),root.subscription_root_id::text,root.retired_at IS NOT NULL,b.model FROM olp.code_paid_bindings b JOIN olp.code_paid_bindings root ON root.id=b.root_id WHERE b.route_id=$1 AND b.api_key_id=$2 AND b.conversation=$3 ORDER BY (b.model=$4) DESC,b.id LIMIT 1 FOR SHARE OF root`, in.Route.ID, in.APIKeyID, conversation, in.Operation.PublicModel()).Scan(&binding.ID, &binding.ParentID, &binding.RootID, &binding.Model, &binding.ProviderID, &binding.SlotID, &binding.CredentialID, &binding.RunnerID, &binding.SubscriptionRootID, &retired, &binding.PublicModel)
	if err == nil && retired {
		return binding, code.Refuse(410, "code_binding_retired")
	}
	if err == nil && binding.SubscriptionRootID != nil {
		return binding, liveCodeTree(ctx, tx, code.Binding{RootID: *binding.SubscriptionRootID})
	}
	return binding, err
}

func paidBillingTarget(ctx context.Context, db database.Queryer, in PaidAdmission, lock bool) error {
	locking := func() string {
		if lock {
			return " FOR SHARE OF p,s,c"
		}
		return ""
	}()
	var liveRestrictions, liveConfiguration, liveLimits []byte
	err := db.QueryRow(ctx, `SELECT s.restrictions,p.configuration,s.limits FROM olp.providers p
 JOIN olp.provider_slots s ON s.provider_id=p.id JOIN olp.provider_credentials c ON c.id=s.credential_id AND c.provider_id=p.id
 LEFT JOIN olp.provider_grants g ON g.credential_id=c.id
 WHERE p.id=$1 AND p.project_id=$2 AND p.state='active' AND p.active_revision_id=$3
 AND s.id=$4 AND s.enabled AND s.credential_id=$5 AND c.revoked_at IS NULL AND c.version=$6
 AND (g.credential_id IS NULL OR (`+grants.LiveCondition+`))
 AND EXISTS(SELECT 1 FROM olp.provider_models m WHERE m.provider_id=p.id AND m.upstream_model=$7 AND m.enabled)
 `+locking, in.Provider.ID, in.Route.ProjectID, in.Provider.RevisionID, in.Slot.ID, *in.Slot.CredentialID, *in.Slot.CredentialVersion, in.Operation.Model).Scan(&liveRestrictions, &liveConfiguration, &liveLimits)
	if errors.Is(err, pgx.ErrNoRows) {
		return code.Refuse(403, "code_paid_target_denied")
	}
	if err != nil {
		return err
	}
	var liveSlot routing.Slot
	var slotLimits routing.Slot
	if err := json.Unmarshal(liveLimits, &slotLimits); err != nil {
		return err
	}
	var configuration routing.Configuration
	if err := json.Unmarshal(liveRestrictions, &liveSlot); err != nil {
		return err
	}
	if err := json.Unmarshal(liveConfiguration, &configuration); err != nil {
		return err
	}
	liveSlot.Enabled = true
	allows := func(slot routing.Slot) bool {
		if in.APIKeyID == "" {
			return slot.AllowsModelRoute(in.Operation.Model, in.Route.Slug)
		}
		return slot.Allows(in.Operation.Model, in.Route.Slug, in.APIKeyID)
	}
	if !allows(liveSlot) || !allows(in.Slot) || !routing.CodePaidLimitsMatch(configuration.Options.Limits, in.Provider.Limits, slotLimits, in.Slot) {
		return code.Refuse(403, "code_paid_target_denied")
	}

	return nil
}

func (s *Store) ResolvePaidModel(ctx context.Context, in Admission, verified keyauthority.Authority) (code.Operation, error) {
	if in.Operation.PublicModel() == in.Operation.Model {
		return in.Operation, nil
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return code.Operation{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var selected *string
	err = tx.QueryRow(ctx, `SELECT (SELECT selected_model FROM (
 SELECT b.selected_model,anchor.conversation,0 AS ownership,anchor.id=(SELECT r.binding_id FROM olp.code_paid_references r WHERE r.route_id=$1 AND r.api_key_id=$2 AND r.external_id=$6 AND NOT r.ambiguous) AS referenced
 FROM olp.code_paid_bindings b JOIN olp.code_paid_bindings anchor ON anchor.root_id=b.root_id WHERE b.route_id=$1 AND b.api_key_id=$2 AND b.model=$3
 UNION ALL
 SELECT p.target_model,b.conversation,1,b.id=(SELECT r.binding_id FROM olp.code_references r WHERE r.route_id=$1 AND r.api_key_id=$2 AND r.external_id=$6 AND NOT r.ambiguous AND r.account_id IS NOT NULL)
 FROM olp.code_bindings b JOIN olp.code_pins p ON p.root_id=b.root_id WHERE b.route_id=$1 AND b.api_key_id=$2 AND p.model=$3
 ) owners WHERE conversation=$4 OR conversation=$5 OR referenced ORDER BY CASE WHEN conversation=$4 THEN 0 WHEN conversation=$5 THEN 1 ELSE 2 END,ownership LIMIT 1)`, in.Route.ID, in.APIKeyID, in.Operation.PublicModel(), in.Operation.Identity.Conversation, in.Operation.Identity.Parent, in.PreviousResponse).Scan(&selected)
	if err != nil {
		return code.Operation{}, err
	}
	pins := func() []code.Pin {
		if selected == nil {
			return nil
		}
		return []code.Pin{{Model: in.Operation.PublicModel(), TargetModel: *selected}}
	}()
	operation, err := in.Route.ResolvePinnedModel(in.Operation, pins)
	if err != nil {
		return code.Operation{}, err
	}
	fresh := verified
	if err := codeAuthorityFor(ctx, tx, in.withOperation(operation), &fresh, codePaidInference); err != nil {
		return code.Operation{}, err
	}
	return operation, nil
}

func (s *Store) ResolvePaidFallback(ctx context.Context, in Admission, verified keyauthority.Authority) (*code.Operation, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if in.Recovery == nil {
		var selected *string
		err := tx.QueryRow(ctx, `SELECT (SELECT b.selected_model FROM olp.code_paid_bindings b JOIN olp.code_paid_bindings anchor ON anchor.root_id=b.root_id WHERE b.route_id=$1 AND b.api_key_id=$2 AND b.model=$3 AND (anchor.conversation=$4 OR anchor.conversation=$5 OR anchor.id=(SELECT r.binding_id FROM olp.code_paid_references r WHERE r.route_id=$1 AND r.api_key_id=$2 AND r.external_id=$6 AND NOT r.ambiguous)) ORDER BY CASE WHEN anchor.conversation=$4 THEN 0 WHEN anchor.conversation=$5 THEN 1 ELSE 2 END LIMIT 1)`, in.Route.ID, in.APIKeyID, in.Operation.PublicModel(), in.Operation.Identity.Conversation, in.Operation.Identity.Parent, in.PreviousResponse).Scan(&selected)
		if err != nil {
			return nil, err
		}
		if selected == nil {
			if !in.InitialRecovery || in.Operation.Identity.Parent != "" || in.PreviousResponse != "" || in.Route.InitialRecoveryAttempts < 1 {
				return nil, nil
			}
			return in.Route.PaidFallbackModel(in.Operation, nil)
		}
		operation, err := in.Route.ResolvePinnedModel(in.Operation, []code.Pin{{Model: in.Operation.PublicModel(), TargetModel: *selected}})
		if err != nil {
			return nil, err
		}
		if _, allowed := in.Route.PaidFallbackTargets[operation.Model]; !allowed {
			return nil, code.Refuse(403, "code_paid_target_denied")
		}
		return &operation, nil
	}
	owner, err := codeRecoverySource(ctx, tx, in)
	if err != nil {
		return nil, err
	}
	pins, err := codePins(ctx, tx, owner.root)
	if err != nil {
		return nil, err
	}
	return in.Route.PaidFallbackModel(in.Operation, pins)
}

func codePaidInitialFallback(ctx context.Context, tx pgx.Tx, in PaidAdmission, current code.Route) error {
	if !in.InitialRecovery || in.Route.InitialRecoveryAttempts < 1 || in.Operation.Identity.Parent != "" || in.PreviousResponse != "" || in.Recovery != nil {
		return code.Refuse(409, "code_recovery_unsafe")
	}
	var occupied bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM olp.code_bindings WHERE route_id=$1 AND api_key_id=$2 AND conversation=$3) OR EXISTS(SELECT 1 FROM olp.code_paid_bindings WHERE route_id=$1 AND api_key_id=$2 AND conversation=$3)`, in.Route.ID, in.APIKeyID, in.Operation.Identity.Conversation).Scan(&occupied)
	if err != nil {
		return err
	}
	if occupied {
		return code.Refuse(409, "code_recovery_unsafe")
	}
	public := code.Operation{Name: in.Operation.Name, Model: in.Operation.PublicModel(), Identity: in.Operation.Identity}
	operations, err := in.Route.RecoveryModels(public, nil)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(operations, func(operation code.Operation) bool { return operation.Model == in.Operation.Model }) {
		return code.Refuse(409, "code_recovery_unsafe")
	}
	currentOperations, err := current.RecoveryModels(public, nil)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(currentOperations, func(operation code.Operation) bool { return operation.Model == in.Operation.Model }) {
		return code.Refuse(409, "code_recovery_policy_changed")
	}
	_, _, availabilityErr := codeRecoveryDestination(ctx, tx, in.Admission, operations)
	if availabilityErr == nil {
		return code.Refuse(409, "code_paid_fallback_not_needed")
	}
	refusal, ok := errors.AsType[*code.Refusal](availabilityErr)
	if !ok || refusal.Code != "code_account_unavailable" {
		return availabilityErr
	}
	return nil
}

func insertPaidCodeBinding(ctx context.Context, tx pgx.Tx, in PaidAdmission, binding paidCodeBinding, found bool, identity code.Identity, referenceRoot string, source *string) (paidCodeBinding, error) {
	parent, parentErr := func() (paidCodeBinding, error) {
		if found {
			return binding, nil
		}
		if identity.Parent == "" {
			return paidCodeBinding{}, nil
		}
		return paidCodeConversation(ctx, tx, in, identity.Parent)
	}()
	if errors.Is(parentErr, pgx.ErrNoRows) {
		return binding, code.Refuse(409, "code_parent_unresolved")
	}
	if parentErr != nil {
		return binding, parentErr
	}
	if referenceRoot != "" && parent.RootID != referenceRoot {
		return binding, code.Refuse(409, "code_response_account_conflict")
	}
	if parent.ID != "" {
		var pinned paidCodeBinding
		err := tx.QueryRow(ctx, `SELECT selected_model,provider_id::text,slot_id::text,credential_id::text,coalesce(runner_id::text,'') FROM olp.code_paid_bindings WHERE root_id=$1 AND model=$2 ORDER BY id LIMIT 1`, parent.RootID, in.Operation.PublicModel()).Scan(&pinned.Model, &pinned.ProviderID, &pinned.SlotID, &pinned.CredentialID, &pinned.RunnerID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return binding, err
		}
		if err == nil && !pinned.matches(in) {
			return binding, code.Refuse(409, "code_paid_target_conflict")
		}
	}
	id := ids.New()
	root := func() string {
		if parent.ID != "" {
			return parent.RootID
		}
		return id
	}()
	parentID := func() *string {
		if found {
			return binding.ParentID
		}
		if parent.ID != "" {
			return &parent.ID
		}
		return nil
	}()
	if _, err := tx.Exec(ctx, `INSERT INTO olp.code_paid_bindings(id,project_id,route_id,api_key_id,conversation,parent_id,root_id,model,selected_model,provider_id,slot_id,credential_id,subscription_root_id,runner_id) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,nullif($14,'')::uuid)`, id, in.Route.ProjectID, in.Route.ID, in.APIKeyID, identity.Conversation, parentID, root, in.Operation.PublicModel(), in.Operation.Model, in.Provider.ID, in.Slot.ID, *in.Slot.CredentialID, source, in.runnerID()); err != nil {
		return binding, err
	}
	return paidCodeBinding{ID: id, ParentID: parentID, RootID: root, Model: in.Operation.Model, PublicModel: in.Operation.PublicModel(), ProviderID: in.Provider.ID, SlotID: in.Slot.ID, CredentialID: *in.Slot.CredentialID, RunnerID: in.runnerID()}, nil
}
