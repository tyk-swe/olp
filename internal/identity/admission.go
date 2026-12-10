package identity

import (
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access"
	"github.com/tyk-swe/olp/internal/domain/problem"
	"github.com/tyk-swe/olp/internal/platform/database"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

func AdmitAuth(s *access.Server, auth *secrets.AuthKey, r *http.Request, action, target string) error {
	source := s.ClientIP(r)
	sourceLimit := 60
	if action == "invitation" {
		sourceLimit = 30
	}
	type admissionBucket struct {
		key   string
		limit int
	}
	buckets := []admissionBucket{{"global", 10000}, {"source:" + source, sourceLimit}}
	if target != "" {
		buckets = append(buckets,
			admissionBucket{"target:" + source + ":" + target, 5},
			admissionBucket{"account:" + target, 30},
		)
	}
	admitted := true
	err := database.WithTx(r.Context(), s.Pool, func(tx pgx.Tx) error {
		for _, bucket := range buckets {
			var count int
			err := tx.QueryRow(r.Context(), `INSERT INTO olp.auth_admission(action,digest,attempts) VALUES($1,$2,1)
				ON CONFLICT(action,digest) DO UPDATE SET attempts=CASE WHEN auth_admission.window_started_at<=now()-interval '1 minute' THEN 1 ELSE LEAST(auth_admission.attempts+1,$3+1) END,
				window_started_at=CASE WHEN auth_admission.window_started_at<=now()-interval '1 minute' THEN now() ELSE auth_admission.window_started_at END RETURNING attempts`,
				action, auth.Digest(secrets.AdmissionDigest, bucket.key), bucket.limit).Scan(&count)
			if err != nil {
				return err
			}
			if count > bucket.limit {
				admitted = false
				break
			}
		}
		_, err := tx.Exec(r.Context(), "DELETE FROM olp.auth_admission WHERE ctid IN(SELECT ctid FROM olp.auth_admission WHERE window_started_at<now()-interval '10 minutes' LIMIT 1000)")
		return err
	})
	if err != nil {
		return err
	}
	if !admitted {
		return problem.Fail(429, "authentication_rate_limited", "Too many attempts. Try again in a minute.")
	}
	return nil
}
