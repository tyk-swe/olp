package refs

import (
	"context"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/resources"
)

func (s *Service) generationResultResolver(ctx context.Context, b *Bindings, identity resources.NativeIdentity) Resolve {
	find := NativeResultLookup(ctx, s.store, identity, nil)
	return func(kind, upstream string) (string, error) {
		key := kind + "\x00" + upstream
		if b != nil {
			if bound := b.bound[key]; bound != nil {
				return bound.ID, nil
			}
		}
		resource, err := find(kind, upstream)
		if err != nil {
			return "", err
		}
		if b != nil {
			b.bound[key] = resource
		}
		return resource.ID, nil
	}
}

func (s *Service) MapResult(ctx context.Context, b *Bindings, identity resources.NativeIdentity, body []byte, doc oif.Document, allowProviderState bool) ([]byte, oif.Document, error) {
	limits := oif.Limits{MaxBytes: int(s.maxResponseBytes)}
	resolve := s.generationResultResolver(ctx, b, identity)
	if doc.Valid() {
		projected, changed, err := ProjectDocument(doc, limits, resolve, allowProviderState)
		if err != nil {
			return nil, oif.Document{}, err
		}
		if !changed {
			return body, doc, nil
		}
		return projected.Bytes(), projected, nil
	}
	mapped, err := ProjectBody(body, limits, resolve, allowProviderState)
	if err != nil {
		return nil, oif.Document{}, err
	}
	return mapped, oif.Document{}, nil
}

func (s *Service) MapFrame(ctx context.Context, b *Bindings, identity resources.NativeIdentity, frame []byte, allowProviderState bool) ([]byte, error) {
	if !FrameHasReferenceCandidate(frame) {
		return frame, nil
	}
	return ProjectFrame(frame, oif.Limits{MaxBytes: int(s.maxEventBytes)}, s.generationResultResolver(ctx, b, identity), allowProviderState)
}
