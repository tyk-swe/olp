package exports

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	StoragePostgres = "postgres"

	// MaxArtifactBytes bounds the compressed size of a single async export artifact (256 MiB).
	MaxArtifactBytes int64 = 256 << 20

	artifactChunkBytes = 1 << 20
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

// PostgresStore stores compressed export artifacts in PostgreSQL so every
// process sharing the database can download and clean them up.
type PostgresStore struct {
	Pool     *pgxpool.Pool
	MaxBytes int64
}

func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{Pool: pool}
}

func (s *PostgresStore) Kind() string { return StoragePostgres }

func newArtifactRef() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func (s *PostgresStore) Put(ctx context.Context, filename, contentType string, body io.Reader) (StoredArtifact, error) {
	if s == nil || s.Pool == nil {
		return StoredArtifact{}, errors.New("export artifact store database is not configured")
	}
	limit := s.MaxBytes
	if limit <= 0 {
		limit = MaxArtifactBytes
	}
	ref, err := newArtifactRef()
	if err != nil {
		return StoredArtifact{}, err
	}
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return StoredArtifact{}, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()

	if _, err := tx.Exec(
		ctx,
		`INSERT INTO olp.request_export_artifacts (ref, content_type, filename, content_length, sha256)
		 VALUES ($1, $2, $3, 0, '')`,
		ref, contentType, filename,
	); err != nil {
		return StoredArtifact{}, err
	}

	digest := sha256.New()
	buf := make([]byte, artifactChunkBytes)
	var total int64
	seq := 0
	for {
		if err := ctx.Err(); err != nil {
			return StoredArtifact{}, err
		}
		n, readErr := io.ReadFull(body, buf)
		if n > 0 {
			total += int64(n)
			if total > limit {
				return StoredArtifact{}, fmt.Errorf("export artifact exceeds maximum size of %d bytes", limit)
			}
			if _, err := tx.Exec(
				ctx,
				`INSERT INTO olp.request_export_artifact_chunks (ref, seq, data) VALUES ($1, $2, $3)`,
				ref, seq, buf[:n],
			); err != nil {
				return StoredArtifact{}, err
			}
			_, _ = digest.Write(buf[:n])
			seq++
		}
		if readErr == io.EOF || readErr == io.ErrUnexpectedEOF {
			break
		}
		if readErr != nil {
			return StoredArtifact{}, readErr
		}
	}

	sum := hex.EncodeToString(digest.Sum(nil))
	if _, err := tx.Exec(
		ctx,
		`UPDATE olp.request_export_artifacts
		 SET content_length = $2, sha256 = $3
		 WHERE ref = $1`,
		ref, total, sum,
	); err != nil {
		return StoredArtifact{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return StoredArtifact{}, err
	}
	return StoredArtifact{
		Storage:       StoragePostgres,
		Ref:           ref,
		ContentType:   contentType,
		Filename:      filename,
		ContentLength: total,
		SHA256:        sum,
	}, nil
}

func (s *PostgresStore) Open(ctx context.Context, ref string) (io.ReadCloser, int64, error) {
	if s == nil || s.Pool == nil || strings.TrimSpace(ref) == "" {
		return nil, 0, ErrArtifactNotFound
	}
	// Read metadata and chunks in a single snapshot, even if a concurrent
	// cleanup deletes the artifact during the download.
	rows, err := s.Pool.Query(ctx, `SELECT a.content_length, c.data
		FROM olp.request_export_artifacts a
		LEFT JOIN olp.request_export_artifact_chunks c ON c.ref = a.ref
		WHERE a.ref = $1 ORDER BY c.seq`, ref)
	if err != nil {
		return nil, 0, err
	}
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, 0, err
		}
		return nil, 0, ErrArtifactNotFound
	}
	var length int64
	reader := &postgresArtifactReader{rows: rows}
	if err := rows.Scan(&length, &reader.chunk); err != nil {
		rows.Close()
		return nil, 0, err
	}
	return reader, length, nil
}

func (s *PostgresStore) Delete(ctx context.Context, ref string) error {
	if s == nil || s.Pool == nil || strings.TrimSpace(ref) == "" {
		return nil
	}
	_, err := s.Pool.Exec(ctx, `DELETE FROM olp.request_export_artifacts WHERE ref = $1`, ref)
	return err
}

type postgresArtifactReader struct {
	rows   pgx.Rows
	chunk  []byte
	offset int
	closed bool
}

func (r *postgresArtifactReader) Read(p []byte) (int, error) {
	if r.closed {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	for r.offset >= len(r.chunk) {
		if !r.rows.Next() {
			err := r.rows.Err()
			r.rows.Close()
			r.closed = true
			if err != nil {
				return 0, err
			}
			return 0, io.EOF
		}
		if err := r.rows.Scan(nil, &r.chunk); err != nil {
			r.rows.Close()
			r.closed = true
			return 0, err
		}
		r.offset = 0
	}
	n := copy(p, r.chunk[r.offset:])
	r.offset += n
	return n, nil
}

func (r *postgresArtifactReader) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	r.rows.Close()
	return nil
}
