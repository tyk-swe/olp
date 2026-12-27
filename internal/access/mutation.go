package access

import (
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/tyk-swe/olp/internal/access/authz"
	"github.com/tyk-swe/olp/internal/access/httpkit"
)

// Event is the audit record of one committed change. Failed records an
// attempt that changed nothing but is still worth a row, such as a failed
// provider validation. Before and After hold optional pre- and post-mutation
// snapshots that are redacted and size-capped before persistence. The zero
// Event records nothing.
type Event struct {
	Action, Resource, ID string
	Project              *string
	Failed               bool
	Before, After        any
}

func (e Event) isZero() bool {
	return e.Action == "" && e.Resource == "" && e.ID == "" && e.Project == nil && !e.Failed && e.Before == nil && e.After == nil
}

// Apply makes the change inside the mutation transaction and names its audit
// record, which the mutation writes before it commits.
type Apply[T any] func(pgx.Tx, authz.Principal, T) (httpkit.Reply, Event, error)

func (s *Server) record(r *http.Request, tx pgx.Tx, p authz.Principal, e Event) error {
	if e.isZero() {
		return nil
	}
	outcome := "success"
	if e.Failed {
		outcome = "failure"
	}
	return auditForProjectWithDiff(r.Context(), tx, r, p.Actor(), e.Action, e.Resource, e.ID, outcome, e.Project, e.Before, e.After)
}

// Unlocked is the lock step of a change that loads and authorizes nothing
// before it applies, such as a create the route requirement already admits.
func Unlocked(pgx.Tx, authz.Principal) (struct{}, error) { return struct{}{}, nil }

type Load[T any] func(pgx.Tx, authz.Principal) (T, error)

func Mutate[T any](s *Server, r *http.Request, plan WritePlan, input any, load Load[T], apply Apply[T]) (httpkit.Reply, error) {
	return mutate(s, r, plan, input, load, apply, update)
}

func Remove[T any](s *Server, r *http.Request, plan WritePlan, input any, load Load[T], apply Apply[T]) (httpkit.Reply, error) {
	return mutate(s, r, plan, input, load, apply, remove)
}

func mutate[T any](s *Server, r *http.Request, plan WritePlan, input any, load Load[T], apply Apply[T], kind command) (httpkit.Reply, error) {
	return write(s, r, plan, kind, func(tx pgx.Tx, p authz.Principal) (httpkit.Reply, bool, error) {
		var current T
		if kind == update {
			value, err := load(tx, p)
			if err != nil {
				return httpkit.Reply{}, false, err
			}
			current = value
		}
		claim, stored, err := s.replay(r, tx, p, input)
		if err != nil {
			return httpkit.Reply{}, false, err
		}
		if stored != nil {
			return *stored, true, nil
		}
		if kind == remove {
			value, err := load(tx, p)
			if err != nil {
				return httpkit.Reply{}, false, err
			}
			current = value
		}
		reply, event, err := apply(tx, p, current)
		if err != nil {
			return httpkit.Reply{}, false, err
		}
		if err := s.record(r, tx, p, event); err != nil {
			return httpkit.Reply{}, false, err
		}
		if err := s.completeReplay(r, tx, claim, reply); err != nil {
			return httpkit.Reply{}, false, err
		}
		return reply, true, nil
	})
}

func Transact[T any](s *Server, r *http.Request, plan WritePlan, load Load[T], apply Apply[T]) (httpkit.Reply, error) {
	return Run(s, r, plan, func(tx pgx.Tx, p authz.Principal) (httpkit.Reply, Event, error) {
		current, err := load(tx, p)
		if err != nil {
			return httpkit.Reply{}, Event{}, err
		}
		return apply(tx, p, current)
	})
}

func Run[T any](s *Server, r *http.Request, plan WritePlan, step func(pgx.Tx, authz.Principal) (T, Event, error)) (T, error) {
	return write(s, r, plan, run, func(tx pgx.Tx, p authz.Principal) (T, bool, error) {
		result, event, err := step(tx, p)
		if err != nil {
			return *new(T), false, err
		}
		if err := s.record(r, tx, p, event); err != nil {
			return *new(T), false, err
		}
		return result, true, nil
	})
}

func Prepare[T any](s *Server, r *http.Request, plan WritePlan, load Load[T]) (T, error) {
	return write(s, r, plan, preflight, func(tx pgx.Tx, p authz.Principal) (T, bool, error) {
		current, err := load(tx, p)
		return current, false, err
	})
}

func Preflight[T any](s *Server, r *http.Request, plan WritePlan, input any, load Load[T]) (T, *httpkit.Reply, error) {
	type prepared struct {
		current T
		stored  *httpkit.Reply
	}
	result, err := write(s, r, plan, preflight, func(tx pgx.Tx, p authz.Principal) (prepared, bool, error) {
		current, err := load(tx, p)
		if err != nil {
			return prepared{}, false, err
		}
		_, stored, err := s.replay(r, tx, p, input)
		if err != nil {
			return prepared{}, false, err
		}
		return prepared{current, stored}, stored != nil, nil
	})
	return result.current, result.stored, err
}

func Serialize[T any](s *Server, r *http.Request, plan WritePlan, step func(pgx.Tx) (T, bool, error)) (T, error) {
	return write(s, r, plan, public, func(tx pgx.Tx, _ authz.Principal) (T, bool, error) { return step(tx) })
}
