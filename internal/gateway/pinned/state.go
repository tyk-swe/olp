package pinned

import (
	"context"
	"errors"
	"net/http"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/resources"
)

type ResourceLookup struct {
	Kind, ID, Missing, Unreadable string
}

func (s *Service) GetResource(ctx context.Context, owner string, lookup ResourceLookup) (*resources.Resource, *fault.Error) {
	resource, err := s.store.Get(ctx, lookup.Kind, owner, lookup.ID)
	if err != nil {
		return nil, lookup.Fault(err)
	}
	return resource, nil
}

func (lookup ResourceLookup) Fault(err error) *fault.Error {
	if errors.Is(err, resources.ErrNotFound) {
		return fault.NotFoundError("not_found", lookup.Missing)
	}
	return fault.ServerError(http.StatusInternalServerError, "internal_error", lookup.Unreadable)
}

func (s *Service) TombstoneNotFound(ctx context.Context, id string, missing, writeFailure *fault.Error) *fault.Error {
	if err := s.store.Tombstone(ctx, id); err != nil && writeFailure != nil {
		return writeFailure
	}
	return missing
}

func (s *Service) ReconcileNotFound(ctx context.Context, id string, missing, writeFailure *fault.Error) *fault.Error {
	commit, cancel := refs.CommitContext(ctx)
	defer cancel()
	return s.TombstoneNotFound(commit, id, missing, writeFailure)
}
