package cache

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/domain/cache"
	"github.com/tyk-swe/olp/internal/platform/coordination"
	"github.com/tyk-swe/olp/internal/platform/secrets"
)

type fakeCommander struct {
	values        map[string]string
	hashes        map[string]map[string]string
	loadedScripts map[string]string
	searchErr     error
	searchErrOnce error
	ftCreateCalls int
	evalSHACalls  int
	evalCalls     int
}

func (f *fakeCommander) Search(_ context.Context, a ...string) ([]coordination.SearchDocument, error) {
	if f.searchErrOnce != nil {
		err := f.searchErrOnce
		f.searchErrOnce = nil
		return nil, err
	}
	start := strings.Index(a[1], "{")
	end := strings.Index(a[1], "}")
	if start < 0 || end <= start {
		return nil, errors.New("unsupported query")
	}
	bucket := a[1][start+1 : end]
	var documents []coordination.SearchDocument
	for key, hash := range f.hashes {
		if hash["bucket"] == bucket && hash["vector"] != "" {
			documents = append(documents, coordination.SearchDocument{Key: key, Doc: map[string]string{"__vector_score": "0"}})
		}
	}
	return documents, f.searchErr
}

func (f *fakeCommander) Do(_ context.Context, a ...string) (any, error) {
	switch a[0] {
	case "EVALSHA":
		f.evalSHACalls++
		if f.loadedScripts != nil {
			if source, ok := f.loadedScripts[a[1]]; ok {
				return f.runScript(source, a)
			}
		}
		return nil, &coordination.CommandError{Cause: errors.New("NOSCRIPT No matching script. Please use EVAL.")}
	case "EVAL":
		f.evalCalls++
		if f.loadedScripts == nil {
			f.loadedScripts = map[string]string{}
		}
		sum := sha1.Sum([]byte(a[1]))
		f.loadedScripts[hex.EncodeToString(sum[:])] = a[1]
		return f.runScript(a[1], a)
	case "FT.CREATE":
		f.ftCreateCalls++
		return "OK", nil
	case "HGET":
		if hash, ok := f.hashes[a[1]]; ok {
			if value, ok := hash[a[2]]; ok {
				return value, nil
			}
		}
		return nil, nil
	case "SET":
		f.values[a[1]] = a[2]
		return "OK", nil
	case "GET":
		if value, ok := f.values[a[1]]; ok {
			return value, nil
		}
		return nil, nil
	case "MGET":
		reply := make([]any, len(a)-1)
		for i, key := range a[1:] {
			if value, ok := f.values[key]; ok {
				reply[i] = value
			}
		}
		return reply, nil
	}
	return nil, errors.New("unsupported command")
}

func (f *fakeCommander) runScript(source string, a []string) (any, error) {
	if source == lookupScript {
		return f.lookup(a)
	}
	if source == putScript {
		hash := map[string]string{"sealed": a[4], "bucket": a[6]}
		if a[7] != "" {
			hash["vector"] = a[7]
		}
		f.hashes[a[3]] = hash
		return int64(1), nil
	}
	return nil, errors.New("unsupported script")
}

func (f *fakeCommander) lookup(a []string) (any, error) {
	n, err := strconv.Atoi(a[2])
	if err != nil {
		return nil, err
	}
	keys := a[3 : 3+n]
	argv := a[3+n:]
	generations := make([]string, n)
	for i, key := range keys {
		if value, ok := f.values[key]; ok {
			generations[i] = value
		} else {
			f.values[key] = argv[i]
			generations[i] = argv[i]
		}
	}
	suffix := strings.Join(generations, ":")
	key := argv[n] + ":" + suffix
	sum := sha1.Sum(fmt.Appendf(nil, "%s:%s", argv[n+1], suffix))
	bucket := hex.EncodeToString(sum[:])
	entry := ""
	if argv[n+2] == "1" {
		entry = f.hashes[key]["sealed"]
	}
	reply := []any{key, bucket, entry}
	for _, generation := range generations {
		reply = append(reply, generation)
	}
	return reply, nil
}

func TestStoreCachesVectorIndexAndUsesEvalSHA(t *testing.T) {
	ring, err := secrets.ParseRingWithUnwrapper(context.Background(), fmt.Appendf(nil, `{"active_version":1,"keys":[{"version":1,"key":%q}]}`, strings.Repeat("01", 32)), nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &fakeCommander{values: map[string]string{}, hashes: map[string]map[string]string{}}
	store := &Store{
		Client:       client,
		Keys:         ring,
		Auth:         secrets.NewAuthKey([]byte(strings.Repeat("k", 32)), "installation"),
		Installation: "installation",
	}
	space := Space{Project: "project", Route: "route", Scope: "key", Fingerprint: "caller"}
	policy := cache.Policy{Mode: "semantic", EmbeddingRoute: "embeddings", AllowUnsealedVectors: true, TTLSeconds: 60}
	vector := []float32{1, 0}

	stored, err := store.Begin(t.Context(), space, []byte("first"))
	if err != nil {
		t.Fatal(err)
	}
	stored.VectorSpace = "embed"
	if err := store.Put(t.Context(), stored, Entry{Body: []byte("answer")}, policy, cache.Controls{}, vector); err != nil {
		t.Fatal(err)
	}
	if client.evalCalls != 2 || client.evalSHACalls != 2 {
		t.Fatalf("after cold Begin+Put: evalCalls=%d evalSHACalls=%d, want 2 and 2", client.evalCalls, client.evalSHACalls)
	}

	ticket, entry, err := store.Lookup(t.Context(), space, []byte("first"), cache.Controls{})
	if err != nil || entry == nil {
		t.Fatalf("warm Lookup failed: entry=%v err=%v", entry, err)
	}
	if err := store.Put(t.Context(), stored, Entry{Body: []byte("answer-2")}, policy, cache.Controls{}, vector); err != nil {
		t.Fatal(err)
	}
	if client.evalCalls != 2 || client.evalSHACalls != 4 {
		t.Fatalf("after warm Lookup+Put: evalCalls=%d evalSHACalls=%d, want 2 and 4", client.evalCalls, client.evalSHACalls)
	}

	ticket.VectorSpace = "embed"
	if _, _, err := store.Nearest(t.Context(), ticket, vector, policy, cache.Controls{}); err != nil {
		t.Fatal(err)
	}
	if client.ftCreateCalls != 1 {
		t.Fatalf("ftCreateCalls=%d after cached Put+Nearest, want 1", client.ftCreateCalls)
	}

	// Observed from FT.SEARCH on the cache image in deploy/compose.yaml on 2026-12-01.
	client.searchErrOnce = &coordination.CommandError{Cause: errors.New("Index with name 'olp:installation:cache:vectors:2' not found in database 0")}
	got, _, err := store.Nearest(t.Context(), ticket, vector, policy, cache.Controls{})
	if err != nil || got == nil || string(got.Body) != "answer-2" {
		t.Fatalf("Nearest after missing index: entry=%v err=%v", got, err)
	}
	if client.ftCreateCalls != 2 {
		t.Fatalf("ftCreateCalls=%d after missing-index recovery, want 2", client.ftCreateCalls)
	}

	client.searchErrOnce = &coordination.CommandError{Ambiguous: true, Cause: errors.New("i/o timeout")}
	if _, _, err := store.Nearest(t.Context(), ticket, vector, policy, cache.Controls{}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("got %v on timeout, want ErrUnavailable", err)
	}
	if client.ftCreateCalls != 2 {
		t.Fatalf("ftCreateCalls=%d after timeout, want 2", client.ftCreateCalls)
	}
}

func TestStoreNamespaceIsolationAndPurge(t *testing.T) {
	ring, err := secrets.ParseRingWithUnwrapper(context.Background(), fmt.Appendf(nil, `{"active_version":1,"keys":[{"version":1,"key":%q}]}`, strings.Repeat("01", 32)), nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &fakeCommander{values: map[string]string{}, hashes: map[string]map[string]string{}}
	store := &Store{
		Client:       client,
		Keys:         ring,
		Auth:         secrets.NewAuthKey([]byte(strings.Repeat("k", 32)), "installation"),
		Installation: "installation",
	}

	// Empty namespace omits "namespace" in JSON so existing entries remain reachable.
	base := Space{Project: "project", Route: "route", Scope: "key", Fingerprint: "caller"}
	encodedSpace, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encodedSpace), `"namespace"`) {
		t.Fatalf("empty Namespace should be omitted from JSON: %s", encodedSpace)
	}

	nsA := base
	nsA.Namespace = "tenant-a"
	nsUpperA := base
	nsUpperA.Namespace = "Tenant-A"
	nsB := base
	nsB.Namespace = "tenant-b"

	policy := cache.Policy{Mode: "semantic", EmbeddingRoute: "embeddings", AllowUnsealedVectors: true, TTLSeconds: 60}
	vector := []float32{1, 0}

	put := func(space Space, body string) {
		t.Helper()
		ticket, err := store.Begin(t.Context(), space, []byte("prompt"))
		if err != nil {
			t.Fatal(err)
		}
		ticket.VectorSpace = "embed"
		if err := store.Put(t.Context(), ticket, Entry{Body: []byte(body)}, policy, cache.Controls{}, vector); err != nil {
			t.Fatal(err)
		}
	}

	put(base, "default-answer")
	put(nsA, "tenant-a-answer")
	put(nsUpperA, "Tenant-A-answer")

	// Exact lookup isolates default, tenant-a, Tenant-A, and tenant-b.
	for _, tc := range []struct {
		name  string
		space Space
		want  string
	}{
		{"default", base, "default-answer"},
		{"tenant-a", nsA, "tenant-a-answer"},
		{"Tenant-A", nsUpperA, "Tenant-A-answer"},
		{"tenant-b", nsB, ""},
	} {
		ticket, entry, err := store.Lookup(t.Context(), tc.space, []byte("prompt"), cache.Controls{})
		if err != nil {
			t.Fatalf("%s exact Lookup error: %v", tc.name, err)
		}
		if tc.want == "" {
			if entry != nil {
				t.Fatalf("%s exact Lookup hit unexpectedly: %s", tc.name, entry.Body)
			}
		} else if entry == nil || string(entry.Body) != tc.want {
			t.Fatalf("%s exact Lookup got %v, want %q", tc.name, entry, tc.want)
		}

		// Semantic lookup isolates buckets by namespace too.
		ticket.VectorSpace = "embed"
		semEntry, _, err := store.Nearest(t.Context(), ticket, vector, policy, cache.Controls{})
		if err != nil {
			t.Fatalf("%s semantic Nearest error: %v", tc.name, err)
		}
		if tc.want == "" {
			if semEntry != nil {
				t.Fatalf("%s semantic Nearest hit unexpectedly: %s", tc.name, semEntry.Body)
			}
		} else if semEntry == nil || string(semEntry.Body) != tc.want {
			t.Fatalf("%s semantic Nearest got %v, want %q", tc.name, semEntry, tc.want)
		}
	}

	// Route purge invalidates all namespaces (default and named) for exact and semantic lookups.
	if err := store.Purge(t.Context(), "route", "route"); err != nil {
		t.Fatal(err)
	}
	for _, space := range []Space{base, nsA, nsUpperA} {
		ticket, entry, err := store.Lookup(t.Context(), space, []byte("prompt"), cache.Controls{})
		if err != nil || entry != nil {
			t.Fatalf("after route purge, exact Lookup(%q) = %v, %v; want miss", space.Namespace, entry, err)
		}
		ticket.VectorSpace = "embed"
		semEntry, _, err := store.Nearest(t.Context(), ticket, vector, policy, cache.Controls{})
		if err != nil || semEntry != nil {
			t.Fatalf("after route purge, semantic Nearest(%q) = %v, %v; want miss", space.Namespace, semEntry, err)
		}
	}

	// Re-store and verify project purge also invalidates all namespaces.
	put(base, "default-answer-2")
	put(nsA, "tenant-a-answer-2")
	if err := store.Purge(t.Context(), "project", "project"); err != nil {
		t.Fatal(err)
	}
	for _, space := range []Space{base, nsA} {
		ticket, entry, err := store.Lookup(t.Context(), space, []byte("prompt"), cache.Controls{})
		if err != nil || entry != nil {
			t.Fatalf("after project purge, exact Lookup(%q) = %v, %v; want miss", space.Namespace, entry, err)
		}
		ticket.VectorSpace = "embed"
		semEntry, _, err := store.Nearest(t.Context(), ticket, vector, policy, cache.Controls{})
		if err != nil || semEntry != nil {
			t.Fatalf("after project purge, semantic Nearest(%q) = %v, %v; want miss", space.Namespace, semEntry, err)
		}
	}
}
