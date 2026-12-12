package sessions

import (
	"context"
	"encoding/json"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/platform/database"
)

const bindingRows = `(SELECT b.id,b.project_id,b.route_id,b.api_key_id,b.conversation,b.parent_id,b.root_id,b.account_id,b.principal,b.created_at,COALESCE(b.retired_at,root.retired_at) retired_at,NULL::uuid paid_provider_id,NULL::uuid paid_slot_id
FROM olp.code_bindings b JOIN olp.code_bindings root ON root.id=b.root_id
UNION ALL
SELECT b.id,b.project_id,b.route_id,b.api_key_id,b.conversation,b.parent_id,b.root_id,NULL::uuid,NULL::text,b.created_at,COALESCE(b.retired_at,root.retired_at),b.provider_id,b.slot_id
FROM olp.code_paid_bindings b JOIN olp.code_paid_bindings root ON root.id=b.root_id)`

const pinProjection = `jsonb_build_object('model',p.model,'target_model',p.target_model,'account_id',p.account_id,'principal',p.principal,'created_at',p.created_at)`

const pinsSelect = `(SELECT coalesce(jsonb_agg(` + pinProjection + ` ORDER BY p.seq),'[]'::jsonb) FROM olp.code_pins p WHERE p.root_id=`

const bindingPins = `CASE WHEN x.paid_provider_id IS NULL THEN ` + pinsSelect + `x.root_id)` + ` ELSE (SELECT coalesce(jsonb_agg(jsonb_build_object('model',p.model,'target_model',p.selected_model,'account_id',NULL,'principal',NULL,'paid_provider_id',p.provider_id,'paid_slot_id',p.slot_id,'created_at',p.created_at) ORDER BY p.created_at,p.id),'[]'::jsonb) FROM olp.code_paid_bindings p WHERE p.root_id=x.root_id) END`

const (
	BindingListQuery = `SELECT x.account_id::text,x.api_key_id::text,x.conversation,
	to_json(x.created_at)#>>'{}',x.id::text,x.paid_provider_id::text,
	x.paid_slot_id::text,x.parent_id::text,` + bindingPins + `,
	x.principal,x.project_id::text,to_json(x.retired_at)#>>'{}',
	x.root_id::text,x.route_id::text FROM ` + bindingRows + ` x`
	bindingDocumentQuery   = `SELECT to_jsonb(x)||jsonb_build_object('pins',` + bindingPins + `) FROM ` + bindingRows + ` x`
	BindingAccountMatchSQL = `(x.account_id=$%[1]d::uuid OR EXISTS(SELECT 1 FROM olp.code_pins p WHERE p.root_id=x.root_id AND p.account_id=$%[1]d::uuid))`
)

type BindingScope struct {
	ProjectID string
	RootID    string
	Paid      bool
}

func (s BindingScope) table() string {
	if s.Paid {
		return "olp.code_paid_bindings"
	}
	return "olp.code_bindings"
}

func ReadBindingScope(ctx context.Context, tx database.Queryer, id string) (BindingScope, error) {
	var project, root string
	var provider *string
	err := tx.QueryRow(ctx, `SELECT x.project_id,x.root_id,x.paid_provider_id FROM `+bindingRows+` x WHERE x.id=$1`, id).Scan(&project, &root, &provider)
	if err != nil {
		return BindingScope{}, err
	}
	return BindingScope{ProjectID: project, RootID: root, Paid: provider != nil}, nil
}

func RetireBinding(ctx context.Context, tx pgx.Tx, scope BindingScope) (json.RawMessage, error) {
	if _, err := tx.Exec(ctx, `UPDATE `+scope.table()+` SET retired_at=now() WHERE id=$1 AND retired_at IS NULL`, scope.RootID); err != nil {
		return nil, err
	}
	var body json.RawMessage
	err := tx.QueryRow(ctx, bindingDocumentQuery+` WHERE x.id=$1`, scope.RootID).Scan(&body)
	return body, err
}
