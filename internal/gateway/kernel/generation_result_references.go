package kernel

import (
	"context"

	"github.com/tyk-swe/olp/internal/domain/oif"
	"github.com/tyk-swe/olp/internal/gateway/refs"
	"github.com/tyk-swe/olp/internal/resources"
)

func (s *Server) generationResultResolver(ctx context.Context, x *Call, identity resources.NativeIdentity) refs.Resolve {
	find := refs.NativeResultLookup(ctx, s.deps.Resources, identity, nil)
	return func(kind, upstream string) (string, error) {
		key := kind + "\x00" + upstream
		if x.generation.resources != nil {
			if bound := x.generation.resources.bound[key]; bound != nil {
				return bound.ID, nil
			}
		}
		resource, err := find(kind, upstream)
		if err != nil {
			return "", err
		}
		if x.generation.resources != nil {
			x.generation.resources.bound[key] = resource
		}
		return resource.ID, nil
	}
}

func (s *Server) mapGenerationResultReferences(ctx context.Context, x *Call, identity resources.NativeIdentity, body []byte) ([]byte, error) {
	return refs.ProjectBody(body, oif.Limits{MaxBytes: int(s.Config.MaxResponseBytes)}, s.generationResultResolver(ctx, x, identity))
}

func (s *Server) mapGenerationReferenceFrame(ctx context.Context, x *Call, identity resources.NativeIdentity, frame []byte) ([]byte, error) {
	if !refs.FrameHasReferenceCandidate(frame) {
		return frame, nil
	}
	return refs.ProjectFrame(frame, oif.Limits{MaxBytes: int(s.Config.MaxEventBytes)}, s.generationResultResolver(ctx, x, identity))
}
