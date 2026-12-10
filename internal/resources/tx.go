package resources

import (
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/tyk-swe/olp/internal/domain/retained"
)

func newUUIDv7() (uuid.UUID, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return uuid.Nil, fmt.Errorf("provider resource id: %w", err)
	}
	return id, nil
}

func ParseLocalID(local string) (string, uuid.UUID, error) {
	i := strings.LastIndexByte(local, '_')
	if i <= 0 {
		return "", uuid.Nil, ErrNotFound
	}
	kind, rest := local[:i], local[i+1:]
	if len(rest) != 32 {
		return "", uuid.Nil, ErrNotFound
	}
	id, err := uuid.Parse(rest[:8] + "-" + rest[8:12] + "-" + rest[12:16] + "-" + rest[16:20] + "-" + rest[20:])
	if err != nil || id == uuid.Nil || LocalID(kind, id) != local {
		return "", uuid.Nil, ErrNotFound
	}
	if !knownResourceKind(kind) {
		return "", uuid.Nil, ErrNotFound
	}
	return kind, id, nil
}

func knownResourceKind(kind string) bool {
	switch kind {
	case KindFile, KindBatch, KindResponse, KindContinuation, KindStrictResponse, KindInteraction,
		KindStrictFile, KindStrictBatch, KindAnthropicFile, KindAnthropicBatch, KindGeminiUpload,
		KindGeminiFile, KindGeminiBatch, KindCloudBatch:
		return true
	default:
		return slices.Contains(retained.Kinds(), kind)
	}
}
