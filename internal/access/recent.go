package access

import (
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

// ConsumeRecent spends the recent authentication the principal's session
// holds for purpose and resource, refusing with 428 reauthentication_required
// unless the session reauthenticated for them within five minutes.
func (s *Server) ConsumeRecent(r *http.Request, tx pgx.Tx, p authz.Principal, purpose, resource string) error {
	if s.consumeRecent == nil {
		return errors.New("recent authentication consumer is not configured")
	}
	return s.consumeRecent(r.Context(), tx, s.auth.Digest(secrets.RecentAuthDigest, CookieValue(r, RecentCookie)), p.SessionID, purpose, resource)
}
