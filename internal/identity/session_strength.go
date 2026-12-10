package identity

import (
	"context"

	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type SessionAuth struct {
	Method string
	MFA    bool
}

func IsLocalLoginEnabled(ctx context.Context, s *access.Server, q database.Queryer) (bool, error) {
	var enabled bool
	err := q.QueryRow(ctx, "SELECT COALESCE((SELECT value='true' FROM olp.settings WHERE key='auth.local_login_enabled'),true)").Scan(&enabled)
	return enabled && !s.LocalLoginDisabled(), err
}

func SessionStrength(ctx context.Context, q database.Queryer, sessionID string) (SessionAuth, error) {
	var strength SessionAuth
	err := q.QueryRow(ctx, "SELECT auth_method,mfa_verified FROM olp.sessions WHERE id=$1", sessionID).Scan(&strength.Method, &strength.MFA)
	return strength, err
}

func MFAConfigured(ctx context.Context, q database.Queryer, userID string) (bool, error) {
	var enabled bool
	err := q.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM olp.mfa_factors WHERE user_id=$1)", userID).Scan(&enabled)
	return enabled, err
}
