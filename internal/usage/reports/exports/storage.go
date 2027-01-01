package exports

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/tyk-swe/olp/internal/export/destination"
	"github.com/tyk-swe/olp/internal/platform/staging"
)

const (
	StorageSpool       = "spool"
	StorageObjectStore = "object_store"

	// MaxArtifactBytes bounds the compressed size of a single async export artifact (256 MiB).
	MaxArtifactBytes int64 = 256 << 20
)

var (
	ErrArtifactNotFound = errors.New("export artifact not found")
)

// StoredArtifact describes a persisted gzip-compressed export artifact.
type StoredArtifact struct {
	Storage       string
	Ref           string
	ContentType   string
	Filename      string
	ContentLength int64
	SHA256        string
}

// ArtifactStore stores, reads, and deletes compressed export artifacts.
type ArtifactStore interface {
	Kind() string
	Put(ctx context.Context, filename, contentType string, body io.Reader) (StoredArtifact, error)
	Open(ctx context.Context, ref string) (io.ReadCloser, int64, error)
	Delete(ctx context.Context, ref string) error
}

// SpoolStore stores compressed export artifacts in a local staging.Spool.
type SpoolStore struct {
	Spool    *staging.Spool
	MaxBytes int64
}

func (s *SpoolStore) Kind() string { return StorageSpool }

func (s *SpoolStore) Put(ctx context.Context, filename, contentType string, body io.Reader) (StoredArtifact, error) {
	if s == nil || s.Spool == nil {
		return StoredArtifact{}, errors.New("export spool is not configured")
	}
	limit := s.MaxBytes
	if limit <= 0 {
		limit = MaxArtifactBytes
	}
	art, err := s.Spool.Put(ctx, staging.Upload{
		Filename:      filename,
		ContentType:   contentType,
		MaximumLength: limit,
		Body:          body,
	})
	if err != nil {
		return StoredArtifact{}, err
	}
	return StoredArtifact{
		Storage:       StorageSpool,
		Ref:           string(art.Handle),
		ContentType:   art.ContentType,
		Filename:      filename,
		ContentLength: art.ContentLength,
		SHA256:        art.Digest,
	}, nil
}

func (s *SpoolStore) Open(_ context.Context, ref string) (io.ReadCloser, int64, error) {
	if s == nil || s.Spool == nil {
		return nil, 0, ErrArtifactNotFound
	}
	opened, err := s.Spool.Open(staging.Handle(ref))
	if errors.Is(err, staging.ErrNotFound) || errors.Is(err, staging.ErrInvalidHandle) {
		return nil, 0, ErrArtifactNotFound
	}
	if err != nil {
		return nil, 0, err
	}
	return opened.File, opened.Artifact.ContentLength, nil
}

func (s *SpoolStore) Delete(_ context.Context, ref string) error {
	if s == nil || s.Spool == nil || strings.TrimSpace(ref) == "" {
		return nil
	}
	err := s.Spool.Remove(staging.Handle(ref))
	if errors.Is(err, staging.ErrNotFound) || errors.Is(err, staging.ErrInvalidHandle) {
		return nil
	}
	return err
}

// ObjectStoreAdapter stores compressed export artifacts in a configured object
// store using destination.Sender.PutObjects.
type ObjectStoreAdapter struct {
	Sender    *destination.Sender
	Store     destination.Store
	KeyPrefix string
	MaxBytes  int64
}

func (o *ObjectStoreAdapter) Kind() string { return StorageObjectStore }

func (o *ObjectStoreAdapter) Put(ctx context.Context, filename, contentType string, body io.Reader) (StoredArtifact, error) {
	if o == nil || o.Sender == nil {
		return StoredArtifact{}, errors.New("object store sender is not configured")
	}
	limit := o.MaxBytes
	if limit <= 0 {
		limit = MaxArtifactBytes
	}
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return StoredArtifact{}, err
	}
	if int64(len(data)) > limit {
		return StoredArtifact{}, fmt.Errorf("export artifact exceeds maximum size of %d bytes", limit)
	}
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:])
	prefix := strings.Trim(o.KeyPrefix, "/")
	key := filename
	if prefix != "" {
		key = prefix + "/" + filename
	}
	if err := o.Sender.PutObjects(ctx, o.Store, []destination.Object{{
		Key:         key,
		ContentType: contentType,
		Body:        data,
	}}); err != nil {
		return StoredArtifact{}, err
	}
	return StoredArtifact{
		Storage:       StorageObjectStore,
		Ref:           key,
		ContentType:   contentType,
		Filename:      filename,
		ContentLength: int64(len(data)),
		SHA256:        digest,
	}, nil
}

func (o *ObjectStoreAdapter) Open(_ context.Context, _ string) (io.ReadCloser, int64, error) {
	return nil, 0, ErrArtifactNotFound
}

func (o *ObjectStoreAdapter) Delete(_ context.Context, _ string) error {
	return nil
}
