package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	codemode "github.com/tyk-swe/olp/internal/code"
	"github.com/tyk-swe/olp/internal/code/adapter"
	"github.com/tyk-swe/olp/internal/domain/attribution"
	"github.com/tyk-swe/olp/internal/domain/ids"
	"github.com/tyk-swe/olp/internal/domain/problem"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/providers/grants"
	"github.com/tyk-swe/olp/internal/routing"
)

type Store struct{ pool *pgxpool.Pool }

func New(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

var codeRefusalReason = regexp.MustCompile(`^code_[a-z_]{1,80}$`)

func (s *Store) ObserveAllowance(ctx context.Context, account string, allowance codemode.Allowance) error {
	if err := allowance.Validate(); err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var document []byte
	if err = tx.QueryRow(ctx, `SELECT allowance FROM olp.code_accounts WHERE id=$1 FOR UPDATE`, account).Scan(&document); err != nil {
		return err
	}
	var current codemode.Allowance
	if len(document) > 0 {
		if err = json.Unmarshal(document, &current); err != nil {
			return err
		}
	}
	merged := current.Merge(allowance)
	if err = merged.Validate(); err != nil {
		return err
	}
	document, err = json.Marshal(merged)
	if err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE olp.code_accounts SET allowance=$2 WHERE id=$1`, account, document); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

type Recovery struct {
	From            string
	Envelope        string
	AccountID       string
	CredentialID    string
	GrantGeneration int64
	RejectedUntil   time.Time
	Number          int
}

type Admission struct {
	InitialRecovery  bool
	Recovery         *Recovery
	Attribution      map[string]string
	Route            codemode.Route
	APIKeyID         string
	EndUserDigest    string
	Operation        codemode.Operation
	ModelProviders   map[string][]string
	ModelSource      *routing.View
	ModelPath        string
	ModelTransport   adapter.Transport
	Providers        []string
	Bound            *codemode.TokenBound
	PreviousResponse string
}

type Permit struct {
	InitialRecovery bool
	Authority       keyauthority.Authority
	Binding         codemode.Binding
	Pin             codemode.Pin
	Account         codemode.Account
	Attempt         codemode.Attempt
}

const bindingColumns = `b.id::text,b.project_id::text,b.route_id::text,b.api_key_id::text,b.conversation,b.parent_id::text,b.root_id::text,b.account_id::text,b.principal,b.created_at,b.retired_at`

func scanBinding(row pgx.Row) (codemode.Binding, error) {
	var b codemode.Binding
	err := row.Scan(&b.ID, &b.ProjectID, &b.RouteID, &b.APIKeyID, &b.Conversation, &b.ParentID, &b.RootID, &b.AccountID, &b.Principal, &b.CreatedAt, &b.RetiredAt)
	return b, err
}

// Admit checks live authority, pins the tree and reserves every hard token
// budget atomically. A returned permit authorizes exactly one dispatch.
func (s *Store) Admit(ctx context.Context, in Admission) (Permit, error) {
	return s.admit(ctx, in, false)
}

// BindConnection pins a WebSocket connection to an account of providers
// without authorizing inference.
func (s *Store) BindConnection(ctx context.Context, route codemode.Route, key string, identity codemode.Identity, model string, providers []string) (Permit, error) {
	if len(route.Models) == 0 {
		return Permit{}, codemode.Refuse(403, "code_model_denied")
	}
	operation := "connect_model"
	if model == "" {
		model = route.Models[0]
		operation = "connect"
	}
	return s.admit(ctx, Admission{Route: route, APIKeyID: key, Operation: codemode.Operation{Name: operation, Model: model, Identity: identity}, Providers: providers}, true)
}

func validateCodeAdmission(in Admission) error {
	if err := attribution.Validate(in.Attribution); err != nil {
		return codemode.Refuse(400, "code_invalid_attribution")
	}
	if in.EndUserDigest != "" && !attribution.ValidEndUserDigest(in.EndUserDigest) {
		return codemode.Refuse(400, "code_end_user_invalid")
	}
	if err := in.Operation.Identity.Validate(); err != nil {
		return err
	}
	if err := problem.ValidateText("operation", in.Operation.Name, 100); err != nil {
		return codemode.Refuse(400, "code_operation_invalid")
	}
	if err := problem.ValidateText("model", in.Operation.Model, 200); err != nil {
		return codemode.Refuse(400, "code_model_invalid")
	}
	return nil
}

func codeReference(ctx context.Context, tx pgx.Tx, in Admission) (codemode.Binding, Admission, error) {
	var reference codemode.Binding
	if in.PreviousResponse == "" {
		return reference, in, nil
	}
	reference, err := scanBinding(tx.QueryRow(ctx, `SELECT `+bindingColumns+` FROM olp.code_references x JOIN olp.code_bindings b ON b.id=x.binding_id
		WHERE x.route_id=$1 AND x.api_key_id=$2 AND x.external_id=$3 AND NOT x.ambiguous AND x.account_id IS NOT NULL`, in.Route.ID, in.APIKeyID, in.PreviousResponse))
	if errors.Is(err, pgx.ErrNoRows) {
		return reference, in, codemode.Refuse(409, "code_parent_unresolved")
	}
	if err != nil {
		return reference, in, err
	}
	identity := in.Operation.Identity
	if (identity.Generic() || (codemode.Identity{Conversation: reference.Conversation}).Generic()) && identity.Conversation != reference.Conversation {
		return reference, in, codemode.Refuse(409, "code_parent_conflict")
	}
	if in.Operation.Identity.Conversation != reference.Conversation && in.Operation.Identity.Parent == "" {
		var exists bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM olp.code_bindings WHERE route_id=$1 AND api_key_id=$2 AND conversation=$3)`, in.Route.ID, in.APIKeyID, in.Operation.Identity.Conversation).Scan(&exists); err != nil {
			return reference, in, err
		}
		if !exists {
			updated := in
			updated.Operation.Identity.Parent = reference.Conversation
			return reference, updated, nil
		}
	}
	return reference, in, nil
}

func (in Admission) withOperation(operation codemode.Operation) Admission {
	providers := func() []string {
		if in.ModelProviders != nil {
			return in.ModelProviders[operation.Model]
		}
		if in.ModelSource != nil && (operation.Model != in.Operation.Model || in.Providers == nil) {
			return in.ModelSource.CodeModelProviders(in.Route, in.ModelPath, operation.Model, in.ModelTransport)
		}
		return in.Providers
	}()
	return Admission{ModelProviders: in.ModelProviders, ModelSource: in.ModelSource, ModelPath: in.ModelPath, ModelTransport: in.ModelTransport, InitialRecovery: in.InitialRecovery, Recovery: in.Recovery, Attribution: in.Attribution, Route: in.Route, APIKeyID: in.APIKeyID, EndUserDigest: in.EndUserDigest, Operation: operation, Providers: providers, Bound: in.Bound, PreviousResponse: in.PreviousResponse}
}

func (s *Store) admit(ctx context.Context, admission Admission, connection bool) (Permit, error) {
	var out Permit
	resolved, err := admission.Route.ResolveModel(admission.Operation)
	if err != nil {
		return out, err
	}
	input := admission.withOperation(resolved)
	if err := validateCodeAdmission(input); err != nil {
		return out, err
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := lockAdmitScope(ctx, tx, input, &out.Authority); err != nil {
		return out, err
	}
	referenced, binding, rootSelection, recoverySelection, err := s.resolveAdmitBinding(ctx, tx, input)
	if err != nil {
		return out, err
	}
	out.Binding = binding
	pins, in, err := resolveAdmitOperation(ctx, tx, referenced, out.Binding.RootID, &out.Authority)
	if err != nil {
		return out, err
	}
	pin, selection, reason, err := resolveAdmitPin(ctx, tx, in, out.Binding, pins, connection)
	if err != nil {
		return out, err
	}
	out.Pin, out.Account = pin, selection.account
	if err := verifyAdmitOwnership(ctx, tx, in, out, connection); err != nil {
		return out, err
	}
	return commitCodeAdmission(ctx, tx, in, out, connection, selection, reason, rootSelection, recoverySelection)
}

func lockAdmitScope(ctx context.Context, tx pgx.Tx, input Admission, authority *keyauthority.Authority) error {
	if err := lockCodeAdmission(ctx, tx, input); err != nil {
		return err
	}
	return codeAuthority(ctx, tx, input, authority)
}

func lockCodeAdmission(ctx context.Context, tx pgx.Tx, in Admission, extra ...database.Scope) error {
	scopes := []database.Scope{
		database.Authority(database.Shared),
		database.Publication(database.Shared),
		database.Root("code_project", in.Route.ProjectID, database.Shared),
		database.Root("code_routes", in.Route.ID, database.Shared),
	}
	if err := database.Acquire(ctx, tx, slices.Concat(scopes, extra)...); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, in.Route.ID+":"+in.APIKeyID)
	return err
}

func (s *Store) resolveAdmitBinding(ctx context.Context, tx pgx.Tx, input Admission) (Admission, codemode.Binding, *codeSelection, *codeSelection, error) {
	reference, referenced, err := codeReference(ctx, tx, input)
	if err != nil {
		return referenced, codemode.Binding{}, nil, nil, err
	}
	var recoverySelection *codeSelection
	if referenced.Recovery != nil {
		if recoverySelection, err = recoverCodeBinding(ctx, tx, referenced); err != nil {
			return referenced, codemode.Binding{}, nil, nil, err
		}
	}
	binding, rootSelection, err := s.bind(ctx, tx, referenced)
	if err != nil {
		return referenced, binding, nil, nil, err
	}
	if referenced.PreviousResponse != "" && reference.RootID != binding.RootID {
		return referenced, binding, nil, nil, codemode.Refuse(409, "code_parent_conflict")
	}
	return referenced, binding, rootSelection, recoverySelection, nil
}

func resolveAdmitOperation(ctx context.Context, tx pgx.Tx, referenced Admission, rootID string, authority *keyauthority.Authority) ([]codemode.Pin, Admission, error) {
	pins, err := codePins(ctx, tx, rootID)
	if err != nil {
		return nil, referenced, err
	}
	selected, err := referenced.Route.ResolvePinnedModel(referenced.Operation, pins)
	if err != nil {
		return nil, referenced, err
	}
	in := referenced.withOperation(selected)
	if selected.Model != referenced.Operation.Model {
		if err := codeAuthorityCheck(ctx, tx, in, authority, codeInference); err != nil {
			return nil, in, err
		}
	}
	return pins, in, nil
}

func resolveAdmitPin(ctx context.Context, tx pgx.Tx, in Admission, binding codemode.Binding, pins []codemode.Pin, connection bool) (codemode.Pin, codeSelection, codemode.DecisionReason, error) {
	switch pinned := slices.IndexFunc(pins, func(p codemode.Pin) bool { return p.Model == in.Operation.PublicModel() }); {
	case pinned >= 0:
		pin := pins[pinned]
		tree, _ := codeTree(binding, pins)
		selection, err := codeAccount(ctx, tx, in, pin.AccountID, binding.RootID, tree)
		return pin, selection, codemode.DecisionPin, err
	case connection:
		pin := codemode.Pin{AccountID: binding.AccountID, Principal: binding.Principal}
		selection, err := codeAccount(ctx, tx, in, pin.AccountID, "", nil)
		return pin, selection, codemode.DecisionConnection, err
	default:
		pin, selection, err := codePin(ctx, tx, in, binding, pins)
		return pin, selection, codemode.DecisionChosen, err
	}
}

func verifyAdmitOwnership(ctx context.Context, tx pgx.Tx, in Admission, out Permit, connection bool) error {
	if out.Account.Principal != out.Pin.Principal {
		return codemode.Refuse(403, "code_principal_changed")
	}
	if in.PreviousResponse != "" {
		var owned bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM olp.code_references WHERE route_id=$1 AND api_key_id=$2 AND external_id=$3 AND account_id=$4 AND NOT ambiguous)`, in.Route.ID, in.APIKeyID, in.PreviousResponse, out.Account.ID).Scan(&owned); err != nil {
			return err
		}
		if !owned {
			return codemode.Refuse(409, "code_response_account_conflict")
		}
	}
	if !connection && !out.Authority.AllowsAttribution(in.Attribution) {
		return codemode.Refuse(409, "code_attribution_changed")
	}
	return nil
}

// MarkDispatched is the irreversible pre-send transition. Network ambiguity
// leaves uncertainty; it cannot be used to authorize a second dispatch.
func (s *Store) MarkDispatched(ctx context.Context, id string) error {
	r, err := s.pool.Exec(ctx, `UPDATE olp.code_attempts SET state='uncertain' WHERE id=$1 AND state='prepared'
		AND (account_id IS NULL OR operation='prewarm' OR created_at>statement_timestamp()-make_interval(secs=>$2))`, id, float64(generationLeaseSeconds))
	if err != nil {
		return err
	}
	if r.RowsAffected() != 1 {
		return codemode.Refuse(409, "code_attempt_already_dispatched")
	}
	return nil
}

func (s *Store) Settle(ctx context.Context, id string, u codemode.Usage) error {
	return s.finish(ctx, id, u, false)
}
func (s *Store) Abort(ctx context.Context, id string) error {
	return s.finish(ctx, id, codemode.Usage{}, true)
}
func (s *Store) finish(ctx context.Context, id string, u codemode.Usage, abort bool) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err = settleCodeTokens(ctx, tx, id, u, abort); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) ObserveHealth(ctx context.Context, accountID string, observation codemode.HealthObservation) error {
	if err := observation.Validate(); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `UPDATE olp.code_accounts SET health=$2,health_observed_at=$3,
		unavailable_until=CASE WHEN $2 IN ('healthy','deactivated') THEN NULL
			ELSE greatest(unavailable_until,coalesce($4::timestamptz,$3::timestamptz+interval '1 minute')) END
		WHERE id=$1 AND health<>'deactivated' AND (health_observed_at IS NULL OR health_observed_at<$3)
		AND ($2<>'healthy' OR unavailable_until IS NULL OR unavailable_until<=now())`, accountID, observation.Status, observation.ObservedAt, observation.RetryAt)
	return err
}

// DeactivateAccount permanently marks a code account as deactivated, clears
// unavailable_until, and lapses its active provider grant in one transaction.
// It is idempotent so concurrent in-flight requests do not emit duplicate
// grant-lapse notifications or fail transactions.
func (s *Store) DeactivateAccount(ctx context.Context, accountID, reason string, observedAt time.Time) error {
	if accountID == "" || observedAt.IsZero() {
		return codemode.Refuse(400, "code_health_invalid")
	}
	if reason == "" {
		reason = "account_deactivated"
	}
	var health string
	var providerID *string
	err := s.pool.QueryRow(ctx, `SELECT health, provider_id::text FROM olp.code_accounts WHERE id=$1`, accountID).Scan(&health, &providerID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && health == "deactivated") {
		return nil
	}
	if err != nil {
		return err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	scopes := []database.Scope{database.Authority(database.Exclusive)}
	lockedProvider := ""
	if providerID != nil && *providerID != "" {
		lockedProvider = *providerID
		scopes = append(scopes, database.Root("providers", lockedProvider, database.Exclusive))
	}
	if err := database.Acquire(ctx, tx, scopes...); err != nil {
		return err
	}
	var credentialID, updatedProviderID *string
	err = tx.QueryRow(ctx, `UPDATE olp.code_accounts
		SET health='deactivated',health_observed_at=$2,unavailable_until=NULL
		WHERE id=$1 AND health<>'deactivated'
		RETURNING credential_id::text, provider_id::text`, accountID, observedAt).Scan(&credentialID, &updatedProviderID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	updatedProvider := ""
	if updatedProviderID != nil {
		updatedProvider = *updatedProviderID
	}
	if updatedProvider != lockedProvider {
		return errors.New("code account provider changed during deactivation")
	}
	if credentialID != nil && *credentialID != "" {
		if _, err = grants.Lapse(ctx, tx, *credentialID, reason); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (s *Store) ObserveAllowanceCharge(ctx context.Context, attemptID string, charge json.RawMessage) error {
	if err := codemode.ValidateAllowanceCharge(charge); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `UPDATE olp.code_attempts SET allowance_charge=$2 WHERE id=$1 AND paid_binding_id IS NULL`, attemptID, []byte(charge))
	return err
}

func (s *Store) ObserveOutcome(ctx context.Context, attemptID string, outcome codemode.Outcome) error {
	if err := outcome.Validate(); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx, `UPDATE olp.code_attempts SET
		upstream_status=coalesce($2,upstream_status),outcome_origin=$3,outcome=$4,outcome_observed_at=$5
		WHERE id=$1 AND (outcome_observed_at IS NULL OR outcome_observed_at<=$5)
		AND (outcome IS NULL OR outcome='headers' OR
		  (outcome IN ('interrupted','canceled','transport_error') AND $3='upstream' AND $4<>'headers'))
		AND (state<>'prepared' OR $3<>'upstream')`,
		attemptID, outcome.UpstreamStatus, outcome.Origin, outcome.Kind, outcome.ObservedAt)
	return err
}

func (s *Store) ObserveReference(ctx context.Context, attemptID, externalID string) error {
	if (codemode.Identity{Conversation: externalID}).Validate() != nil {
		return codemode.Refuse(400, "code_response_reference_invalid")
	}
	_, err := s.pool.Exec(ctx, `SELECT olp.observe_code_reference($1,$2)`, attemptID, externalID)
	return err
}

func (s *Store) RecordRefusal(ctx context.Context, route codemode.Route, keyID, digest, code string) error {
	if digest != "" && !attribution.ValidEndUserDigest(digest) {
		return codemode.Refuse(400, "code_end_user_invalid")
	}
	if !codeRefusalReason.MatchString(code) {
		return codemode.Refuse(400, "code_refusal_invalid")
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO olp.code_refusals(id,project_id,route_id,api_key_id,code,end_user_digest) SELECT $1,$2,$3,k.id,$5,$6 FROM olp.api_keys k WHERE k.id=$4 AND k.project_id=$2`, ids.New(), route.ProjectID, route.ID, keyID, code, digest)
	return err
}

func commitCodeAdmission(ctx context.Context, tx pgx.Tx, in Admission, out Permit, connection bool, selection codeSelection, reason codemode.DecisionReason, rootSelection, recoverySelection *codeSelection) (Permit, error) {
	var err error
	if connection {
		if _, err := tx.Exec(ctx, `UPDATE olp.code_bindings SET socket_bound=true WHERE id=$1 AND NOT socket_bound`, out.Binding.RootID); err != nil {
			return out, err
		}
		decisionSelection := func() codeSelection {
			if rootSelection != nil && rootSelection.account.ID == selection.account.ID {
				return *rootSelection
			}
			return selection
		}()
		if err = recordCodeDecision(ctx, tx, in, out.Binding, nil, decisionSelection, codemode.DecisionConnection); err != nil {
			return out, err
		}
		return out, tx.Commit(ctx)
	}
	out.InitialRecovery = in.InitialRecovery && out.Binding.ParentID == nil && in.Operation.Identity.Parent == "" && in.PreviousResponse == "" && in.Route.InitialRecoveryAttempts > 0
	out.Attempt = codemode.Attempt{ID: ids.New(), ProjectID: in.Route.ProjectID, RouteID: in.Route.ID, RouteRevisionID: in.Route.RevisionID, APIKeyID: in.APIKeyID, Attribution: in.Attribution, EndUserDigest: in.EndUserDigest, BindingID: out.Binding.ID, AccountID: out.Account.ID, Operation: in.Operation.Name, Model: in.Operation.Model, RequestedModel: new(in.Operation.PublicModel()), State: "prepared"}
	if in.Bound != nil {
		if err = in.Bound.Validate(); err != nil {
			return out, err
		}
		out.Attempt.ReservedTokens = in.Bound.Tokens
		out.Attempt.BoundEvidence = &in.Bound.Evidence
	}
	err = tx.QueryRow(ctx, `INSERT INTO olp.code_attempts(id,project_id,route_id,api_key_id,binding_id,account_id,operation,model,state,reserved_tokens,bound_evidence,route_revision_id,end_user_digest,attribution,initial_recovery,recovery_from,requested_model,created_at)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,'prepared',$9,$10,$11,$12,$13,$14,$15,$16,statement_timestamp()) RETURNING created_at`, out.Attempt.ID, in.Route.ProjectID, in.Route.ID, in.APIKeyID, out.Binding.ID, out.Account.ID, in.Operation.Name, in.Operation.Model, out.Attempt.ReservedTokens, out.Attempt.BoundEvidence, in.Route.RevisionID, in.EndUserDigest, attribution.JSON(in.Attribution), out.InitialRecovery, codeRecoveryFrom(in.Recovery), in.Operation.PublicModel()).Scan(&out.Attempt.CreatedAt)
	if err != nil {
		return out, err
	}
	decisionSelection, decisionReason := func() (codeSelection, codemode.DecisionReason) {
		if recoverySelection != nil && recoverySelection.account.ID == selection.account.ID {
			return *recoverySelection, codemode.DecisionChosen
		}
		if rootSelection != nil && reason == codemode.DecisionChosen && rootSelection.account.ID == selection.account.ID {
			return *rootSelection, reason
		}
		return selection, reason
	}()
	if err = recordCodeDecision(ctx, tx, in, out.Binding, &out.Attempt.ID, decisionSelection, decisionReason); err != nil {
		return out, err
	}
	if err = reserveCodeTokens(ctx, tx, out.Attempt, in.Bound); err != nil {
		return out, err
	}
	if err = tx.Commit(ctx); err != nil {
		return out, err
	}
	return out, nil
}
