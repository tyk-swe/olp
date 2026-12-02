package cache

import (
	"cmp"
	"context"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/tyk-swe/olp/internal/domain/cachepolicy"
	"github.com/tyk-swe/olp/internal/platform/coordination"
)

type vectorIndexKey struct {
	client cacheClient
	name   string
}

var knownVectorIndexes sync.Map

func vectorIndexCacheKey(client cacheClient, name string) (vectorIndexKey, bool) {
	if client == nil || !reflect.TypeOf(client).Comparable() {
		return vectorIndexKey{}, false
	}
	return vectorIndexKey{client: client, name: name}, true
}

// index returns the vector index for a dimension, creating it on first use.
// Creating with IF NOT EXISTS semantics is not available, so an existing index
// reports an error that FT.INFO confirms is benign.
func (s *Store) index(ctx context.Context, dimension int) (string, error) {
	name := s.prefix() + "vectors:" + strconv.Itoa(dimension)
	if key, ok := vectorIndexCacheKey(s.Client, name); ok {
		if _, cached := knownVectorIndexes.Load(key); cached {
			return name, nil
		}
	}
	return s.createIndex(ctx, dimension)
}

func (s *Store) createIndex(ctx context.Context, dimension int) (string, error) {
	name := s.prefix() + "vectors:" + strconv.Itoa(dimension)
	_, err := s.Client.Do(ctx, "FT.CREATE", name, "ON", "HASH", "PREFIX", "1", s.prefix()+"entry:", "SCHEMA", "bucket", "TAG", "vector", "VECTOR", "HNSW", "6", "TYPE", "FLOAT32", "DIM", strconv.Itoa(dimension), "DISTANCE_METRIC", "COSINE")
	if err != nil {
		// Do not inspect or log server text: it may contain cache content.
		if _, check := s.Client.Do(ctx, "FT.INFO", name); check != nil {
			return "", ErrUnavailable
		}
	}
	if key, ok := vectorIndexCacheKey(s.Client, name); ok {
		knownVectorIndexes.Store(key, struct{}{})
	}
	return name, nil
}

func isMissingIndex(err error) bool {
	cause := err
	if command, ok := errors.AsType[*coordination.CommandError](err); ok {
		if command.Ambiguous || command.Cause == nil {
			return false
		}
		cause = command.Cause
	}
	msg := strings.ToLower(cause.Error())
	return strings.Contains(msg, "no such index") ||
		strings.Contains(msg, "index not found") ||
		strings.Contains(msg, "unknown index") ||
		(strings.HasPrefix(msg, "index with name '") && strings.Contains(msg, "' not found in database "))
}

func (s *Store) vectorBucket(ticket Ticket) string {
	if ticket.VectorSpace == "" {
		return ticket.Bucket
	}
	return s.digest([]string{ticket.Bucket, ticket.VectorSpace})
}

type candidate struct {
	key       string
	score     float64
	sealed    string
	hasSealed bool
}

func (s *Store) generationsCurrent(ctx context.Context, ticket Ticket) (bool, error) {
	if len(ticket.GenerationKeys) == 0 || len(ticket.GenerationKeys) != len(ticket.GenerationValues) {
		return false, nil
	}
	args := append([]string{"MGET"}, ticket.GenerationKeys...)
	value, err := s.Client.Do(ctx, args...)
	if err != nil {
		return false, ErrUnavailable
	}
	list, ok := value.([]any)
	if !ok || len(list) != len(ticket.GenerationKeys) {
		return false, ErrUnavailable
	}
	for i, item := range list {
		current, err := replyString(item)
		if err != nil {
			return false, err
		}
		if current != ticket.GenerationValues[i] {
			return false, nil
		}
	}
	return true, nil
}

func (s *Store) Nearest(ctx context.Context, ticket Ticket, vector []float32, policy cachepolicy.Policy, controls cachepolicy.Controls) (*Entry, float64, error) {
	current, err := s.generationsCurrent(ctx, ticket)
	if err != nil {
		return nil, 0, err
	}
	if !current {
		return nil, 0, nil
	}
	p := policy.Effective()
	name, err := s.index(ctx, len(vector))
	if err != nil {
		return nil, 0, err
	}
	query := "(@bucket:{" + s.vectorBucket(ticket) + "})=>[KNN " + strconv.Itoa(p.MaxCandidates) + " @vector $v]"
	searchArgs := []string{name, query, "PARAMS", "2", "v", vectorBytes(vector), "RETURN", "2", "__vector_score", "sealed", "LIMIT", "0", strconv.Itoa(p.MaxCandidates), "DIALECT", "2"}
	documents, err := s.Client.Search(ctx, searchArgs...)
	if err != nil && isMissingIndex(err) {
		if key, ok := vectorIndexCacheKey(s.Client, name); ok {
			knownVectorIndexes.Delete(key)
		}
		name, err = s.createIndex(ctx, len(vector))
		if err != nil {
			return nil, 0, err
		}
		searchArgs[0] = name
		documents, err = s.Client.Search(ctx, searchArgs...)
	}
	if err != nil {
		return nil, 0, ErrUnavailable
	}
	candidates, err := s.searchCandidates(documents, p)
	if err != nil {
		return nil, 0, err
	}
	for _, c := range candidates {
		candidateTicket := Ticket{Key: c.key, Bucket: ticket.Bucket, VectorSpace: ticket.VectorSpace}
		var entry *Entry
		if c.hasSealed {
			entry, err = s.open(candidateTicket, c.sealed, controls)
		} else {
			entry, err = s.get(ctx, candidateTicket, controls)
		}
		if err != nil {
			return nil, 0, err
		}
		if entry != nil {
			return entry, c.score, nil
		}
	}
	return nil, 0, nil
}

func (s *Store) searchCandidates(documents []coordination.SearchDocument, p cachepolicy.Policy) ([]candidate, error) {
	candidates := make([]candidate, 0, len(documents))
	prefix := s.prefix() + "entry:"
	for _, document := range documents {
		if !strings.HasPrefix(document.Key, prefix) {
			return nil, ErrUnavailable
		}
		distance, err := strconv.ParseFloat(document.Doc["__vector_score"], 64)
		if err != nil {
			return nil, ErrUnavailable
		}
		similarity := 1 - distance
		if similarity >= p.SimilarityThreshold && similarity <= 1.000001 {
			sealed, hasSealed := document.Doc["sealed"]
			candidates = append(candidates, candidate{key: document.Key, score: min(similarity, 1), sealed: sealed, hasSealed: hasSealed})
		}
	}
	slices.SortStableFunc(candidates, func(a, b candidate) int {
		if a.score != b.score {
			return cmp.Compare(b.score, a.score)
		}
		return strings.Compare(a.key, b.key)
	})
	return candidates, nil
}
