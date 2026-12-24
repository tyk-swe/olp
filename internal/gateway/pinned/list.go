package pinned

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/tyk-swe/olp/internal/gateway/fault"
	keyauthority "github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/secrets"
	"github.com/tyk-swe/olp/internal/resources"
)

func (s *Service) AuthorizeListedResource(ctx context.Context, authority keyauthority.Authority, res *resources.Resource) *fault.Error {
	if s.resolver == nil {
		return fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "Provider state is unavailable.")
	}
	operation := "batch"
	if res.Kind == resources.KindFile {
		operation = RetainedFileOperation(res)
	}
	resolved, err := s.resolver.ResolveCurrent(ctx, res, operation)
	if errors.Is(err, resources.ErrUnavailable) || errors.Is(err, resources.ErrNoRows) {
		return PinUnavailable()
	}
	if err != nil {
		return fault.ServerError(http.StatusInternalServerError, "internal_error", "The stored target could not be rebuilt.")
	}
	if !authority.Allows("inference", resolved.Route.Slug, resolved.Route.ProjectID, s.now()) {
		return fault.NotFoundError("not_found", "No "+res.Kind+" with this identifier exists for this key.")
	}
	return nil
}

func (s *Service) AuthorizeListedResources(ctx context.Context, authority keyauthority.Authority, rows []*resources.Resource) ([]*fault.Error, *fault.Error) {
	if len(rows) == 0 {
		return nil, nil
	}
	if s.resolver == nil {
		return nil, fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "Provider state is unavailable.")
	}
	requests := make([]resources.ResolveRequest, len(rows))
	for i, res := range rows {
		operation := "batch"
		if res.Kind == resources.KindFile {
			operation = RetainedFileOperation(res)
		}
		requests[i] = resources.ResolveRequest{Resource: res, Operation: operation}
	}
	resolved, err := s.resolver.ResolveBatch(ctx, requests)
	if err != nil {
		return nil, fault.ServerError(http.StatusInternalServerError, "internal_error", "The stored target could not be rebuilt.")
	}
	now := s.now()
	errs := make([]*fault.Error, len(rows))
	for i, res := range rows {
		r := resolved[i]
		if errors.Is(r.Err, resources.ErrUnavailable) || errors.Is(r.Err, resources.ErrNoRows) {
			errs[i] = PinUnavailable()
			continue
		}
		if r.Err != nil {
			errs[i] = fault.ServerError(http.StatusInternalServerError, "internal_error", "The stored target could not be rebuilt.")
			continue
		}
		if !authority.Allows("inference", r.Pin.Route.Slug, r.Pin.Route.ProjectID, now) {
			errs[i] = fault.NotFoundError("not_found", "No "+res.Kind+" with this identifier exists for this key.")
		}
	}
	return errs, nil
}

const RetainedListCursorPrefix = "cursor_"

func (s *Service) retainedListCursorCipher(owner string) (cipher.AEAD, error) {
	if s.digester == nil {
		return nil, errors.New("retained cursor key is unavailable")
	}
	block, err := aes.NewCipher(s.digester.Digest(secrets.RetainedListCursorDigest, owner))
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (s *Service) ListedResourcePage(owner, param string, limit int, token string, fetch func(resources.ListCursor, int) ([]*resources.Resource, *fault.Error), authorize func([]*resources.Resource) ([]*fault.Error, *fault.Error)) ([]*resources.Resource, string, *fault.Error) {
	anchor := resources.ListCursor{ID: token}
	if encoded, ok := strings.CutPrefix(token, RetainedListCursorPrefix); ok {
		if len(encoded) > 160 {
			return nil, "", fault.InvalidRequest("invalid_value", "The continuation cursor is invalid.", &param)
		}
		codec, err := s.retainedListCursorCipher(owner)
		if err != nil {
			return nil, "", fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "The continuation cursor is unavailable.")
		}
		raw, err := base64.RawURLEncoding.DecodeString(encoded)
		if err != nil {
			return nil, "", fault.InvalidRequest("invalid_value", "The continuation cursor is invalid.", &param)
		}
		decoded, err := codec.Open(nil, nil, raw, nil)
		if err != nil {
			return nil, "", fault.InvalidRequest("invalid_value", "The continuation cursor is invalid.", &param)
		}
		stamp, id, ok := strings.Cut(string(decoded), "|")
		if !ok || id == "" {
			return nil, "", fault.InvalidRequest("invalid_value", "The continuation cursor is invalid.", &param)
		}
		createdAt, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			return nil, "", fault.InvalidRequest("invalid_value", "The continuation cursor is invalid.", &param)
		}
		anchor = resources.ListCursor{ID: id, CreatedAt: &createdAt}
	}
	page, next, pageErr := listedResourcePage(limit, anchor, fetch, authorize)
	if pageErr != nil || next.ID == "" || len(page) > 0 && page[len(page)-1].ID == next.ID {
		return page, next.ID, pageErr
	}
	codec, err := s.retainedListCursorCipher(owner)
	if err != nil {
		return nil, "", fault.ServerError(http.StatusServiceUnavailable, "provider_state_unavailable", "The continuation cursor is unavailable.")
	}
	payload := next.CreatedAt.UTC().Format(time.RFC3339Nano) + "|" + next.ID
	return page, RetainedListCursorPrefix + base64.RawURLEncoding.EncodeToString(codec.Seal(nil, nil, []byte(payload), nil)), nil
}

func listedResourcePage(limit int, anchor resources.ListCursor, fetch func(cursor resources.ListCursor, count int) ([]*resources.Resource, *fault.Error), authorize func([]*resources.Resource) ([]*fault.Error, *fault.Error)) ([]*resources.Resource, resources.ListCursor, *fault.Error) {
	page := make([]*resources.Resource, 0, limit)
	cursor := anchor
	for remaining := limit + 400; remaining > 0; {
		count := min(remaining, max(limit+1-len(page), 101))
		rows, fetchErr := fetch(cursor, count+1)
		if fetchErr != nil {
			return nil, resources.ListCursor{}, fetchErr
		}
		chunk := rows[:min(len(rows), count)]
		if len(chunk) > 0 {
			authErrs, batchErr := authorize(chunk)
			if batchErr != nil {
				return nil, resources.ListCursor{}, batchErr
			}
			for i, row := range chunk {
				cursor = resources.ListCursor{ID: row.ID, CreatedAt: &row.CreatedAt}
				if authErr := authErrs[i]; authErr != nil {
					if authErr.Status != http.StatusNotFound && authErr.Status != http.StatusConflict {
						return nil, resources.ListCursor{}, authErr
					}
					continue
				}
				if len(page) == limit {
					last := page[len(page)-1]
					return page, resources.ListCursor{ID: last.ID, CreatedAt: &last.CreatedAt}, nil
				}
				page = append(page, row)
			}
		}
		if len(rows) <= count {
			return page, resources.ListCursor{}, nil
		}
		remaining -= count
	}
	return page, cursor, nil
}
