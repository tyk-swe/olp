package sessions

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type commandFunc func(...string) (any, error)

func (f commandFunc) Do(_ context.Context, args ...string) (any, error) { return f(args...) }

func sessionStore(t *testing.T, command commandFunc) *Store {
	t.Helper()
	store, err := New(command, "test:one")
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func TestStoreValidationAndReplies(t *testing.T) {
	t.Parallel()
	for _, namespace := range []string{"", "invalid{tag}", "a b", strings.Repeat("x", 129)} {
		if _, err := New(commandFunc(func(...string) (any, error) { return nil, nil }), namespace); err == nil {
			t.Error(namespace)
		}
	}
	if _, err := New(nil, "valid"); err == nil {
		t.Error("nil store")
	}
	ctx := t.Context()
	for _, tc := range []struct {
		reply any
		ok    bool
		err   error
	}{
		{0, false, nil},
		{int64(1), true, nil},
		{2, false, errMalformedSessionState},
		{"1", false, errMalformedSessionState},
	} {
		store := sessionStore(t, func(...string) (any, error) { return tc.reply, nil })
		if ok, err := store.Create(ctx, Record{}); ok != tc.ok || !errors.Is(err, tc.err) {
			t.Error(tc, ok, err)
		}
		if ok, err := store.Certify(ctx, "id", Binding{}, "server", Certified); ok != tc.ok || !errors.Is(err, tc.err) {
			t.Error(tc, ok, err)
		}
		if ok, err := store.Delete(ctx, "id", Binding{}); ok != tc.ok || !errors.Is(err, tc.err) {
			t.Error(tc, ok, err)
		}
		if ok, err := store.Initialize(ctx, "id", Binding{}); ok != tc.ok || !errors.Is(err, tc.err) {
			t.Error(tc, ok, err)
		}
	}
	storeErr := errors.New("valkey unavailable")
	failing := sessionStore(t, func(...string) (any, error) { return nil, storeErr })
	if ok, err := failing.Initialize(ctx, "id", Binding{}); ok || !errors.Is(err, storeErr) {
		t.Errorf("failing Initialize = (%v, %v), want (false, %v)", ok, err, storeErr)
	}
}

func TestFederatedSessionAndLegacyCompatibility(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	binding := Binding{installationID: "inst-1", projectID: "proj-1", principal: principalIdentity{id: "key-1"}}

	t.Run("legacy single-toolset Valkey hash decodes cleanly", func(t *testing.T) {
		legacyFields := []any{
			"installation_id", "inst-1",
			"project_id", "proj-1",
			"principal_digest", binding.scope(),
			"protocol", "2025-11-25",
			"toolset_id", "ts-1",
			"toolset_revision_id", "rev-1",
			"release_id", "rel-1",
			"initialized", "1",
			"cert:srv-1", "certified",
		}
		store := sessionStore(t, func(...string) (any, error) { return legacyFields, nil })
		rec, found, err := store.Access(ctx, "sess-legacy", binding)
		if err != nil || !found {
			t.Fatalf("Access legacy = (%+v, %v, %v)", rec, found, err)
		}
		if rec.IsFederated() || len(rec.PinnedToolsets()) != 1 || rec.PinnedToolsets()[0].ID != "ts-1" || rec.PinnedToolsets()[0].RevisionID != "rev-1" {
			t.Fatalf("PinnedToolsets = %+v", rec.PinnedToolsets())
		}
		if rec.SupportsResources() || rec.SupportsPrompts() {
			t.Fatalf("expected legacy record to have no resource/prompt capabilities: %+v", rec.Capabilities)
		}
		if rec.Certification("srv-1") != Certified {
			t.Fatalf("Certification(srv-1) = %q, want certified", rec.Certification("srv-1"))
		}
	})

	t.Run("federated multi-toolset record and capabilities round-trip", func(t *testing.T) {
		var savedFields []any
		store := sessionStore(t, func(args ...string) (any, error) {
			if len(args) >= 15 {
				savedFields = []any{
					"installation_id", args[8],
					"project_id", args[9],
					"principal_digest", args[10],
					"protocol", args[11],
					"toolset_id", args[12],
					"toolset_revision_id", args[13],
					"release_id", args[14],
					"initialized", "1",
				}
				for i := 15; i+1 < len(args); i += 2 {
					k, v := args[i], args[i+1]
					if k == "toolsets" || strings.HasPrefix(k, "cap:") || strings.HasPrefix(k, "cert:") {
						savedFields = append(savedFields, k, v)
					} else {
						savedFields = append(savedFields, "cert:"+k, v)
					}
				}
				return int64(1), nil
			}
			return savedFields, nil
		})
		created, err := store.Create(ctx, Record{
			ID:                "sess-fed",
			Binding:           binding,
			Protocol:          "2025-11-25",
			ToolsetID:         "ts-1",
			ToolsetRevisionID: "rev-1",
			Toolsets: []PinnedToolset{
				{ID: "ts-1", RevisionID: "rev-1"},
				{ID: "ts-2", RevisionID: "rev-2"},
			},
			ReleaseID: "rel-1",
			Certifications: map[string]Certification{
				"srv-1": Certified,
				"srv-2": Certified,
			},
			Capabilities: map[string]ServerCapabilities{
				"srv-1": {Resources: true},
				"srv-2": {Resources: true, Prompts: true},
			},
		})
		if err != nil || !created {
			t.Fatalf("Create = (%v, %v)", created, err)
		}
		rec, found, err := store.Access(ctx, "sess-fed", binding)
		if err != nil || !found {
			t.Fatalf("Access = (%+v, %v, %v)", rec, found, err)
		}
		if !rec.IsFederated() || len(rec.PinnedToolsets()) != 2 {
			t.Fatalf("PinnedToolsets = %+v", rec.PinnedToolsets())
		}
		if rec.ToolsetID != "ts-1" || rec.ToolsetRevisionID != "rev-1" {
			t.Fatalf("primary toolset fields = (%q, %q)", rec.ToolsetID, rec.ToolsetRevisionID)
		}
		if !rec.SupportsResources() || !rec.SupportsPrompts() {
			t.Fatalf("capabilities = %+v", rec.Capabilities)
		}
		if !rec.ServerCapabilities("srv-1").Resources || rec.ServerCapabilities("srv-1").Prompts {
			t.Fatalf("srv-1 caps = %+v", rec.ServerCapabilities("srv-1"))
		}
		if !rec.ServerCapabilities("srv-2").Resources || !rec.ServerCapabilities("srv-2").Prompts {
			t.Fatalf("srv-2 caps = %+v", rec.ServerCapabilities("srv-2"))
		}
	})
}
