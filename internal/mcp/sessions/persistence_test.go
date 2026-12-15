package sessions

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/identity/authority"
	"github.com/tyk-swe/olp/internal/platform/coordination"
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

func TestSessionPersistence(t *testing.T) {
	t.Parallel()
	principal := authority.Authority{ID: "key", InstallationID: "install", ProjectID: new("project"), WorkloadIssuerID: new("issuer"), EndUserDigest: "alice"}
	binding := BindingOf(principal)
	id, err := NewID()
	if err != nil {
		t.Fatal(err)
	}
	record := Record{
		ID:                id,
		Binding:           binding,
		Protocol:          "version",
		ToolsetID:         "tools",
		ToolsetRevisionID: "revision",
		ReleaseID:         "release",
		Certifications:    map[string]Certification{"a": Certified, "b": Drifted},
	}
	var fields []any
	store := sessionStore(t, func(args ...string) (any, error) {
		if fields != nil {
			return fields, nil
		}
		values := args[5:]
		if values[1] != strconv.FormatInt(IdleTimeout.Milliseconds(), 10) || values[2] != strconv.Itoa(MaxPerKey) {
			t.Fatal("wrong lifetime or capacity")
		}
		fields = []any{
			"initialized", "0",
			"installation_id", values[3],
			"project_id", values[4],
			"principal_digest", values[5],
			"protocol", values[6],
			"toolset_id", values[7],
			"toolset_revision_id", values[8],
			"release_id", values[9],
		}
		for i := 10; i < len(values); i += 2 {
			fields = append(fields, "cert:"+values[i], values[i+1])
		}
		return int64(1), nil
	})
	if ok, err := store.Create(t.Context(), record); !ok || err != nil {
		t.Fatal(ok, err)
	}
	got, ok, err := store.Access(t.Context(), id, binding)
	if err != nil || !ok || !reflect.DeepEqual(got, record) || got.Certification("missing") != Invalid || got.Binding.ProjectID() != "project" {
		t.Fatal(got, ok, err)
	}
	project, install, user, delegated, task := principal, principal, principal, principal, principal
	project.ProjectID = new("other")
	install.InstallationID = "other"
	user.EndUserDigest = "bob"
	delegated.DelegationTokenDigest = "delegated"
	task.TaskCapability = &authority.TaskCapability{Digest: "task"}
	for _, other := range []authority.Authority{project, install, user, delegated, task} {
		if got, found, err := store.Access(t.Context(), id, BindingOf(other)); err != nil || found || got.ID != "" {
			t.Error("disclosed session across bindings", got, err)
		}
	}
	if VerifiedEndUser(authority.Authority{EndUserDigest: "untrusted"}) != "" {
		t.Error("unverified end user")
	}
	for _, bad := range []any{
		"bad",
		[]any{"odd"},
		[]any{"name", 123},
		[]any{"initialized", "0"},
		append(slices.Clone(fields), "cert:c", "unknown"),
		append(slices.Clone(fields), "cert:", "invalid"),
	} {
		invalid := sessionStore(t, func(...string) (any, error) { return bad, nil })
		if _, found, err := invalid.Access(t.Context(), id, binding); !errors.Is(err, errMalformedSessionState) || found {
			t.Error(bad, err)
		}
	}
}

func TestStoreReplies(t *testing.T) {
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
		if err := store.Initialize(ctx, "id", Binding{}); !errors.Is(err, tc.err) {
			t.Error(tc, err)
		}
	}
	for _, ambiguous := range []bool{true, false} {
		failure := &coordination.CommandError{Cause: errors.New("NOSCRIPT"), Ambiguous: ambiguous}
		calls := 0
		store := sessionStore(t, func(args ...string) (any, error) {
			calls++
			if calls == 1 {
				return nil, failure
			}
			if args[0] != "EVAL" || args[1] == "" {
				t.Fatal("missing script fallback")
			}
			return 1, nil
		})
		ok, err := store.Delete(ctx, "id", Binding{})
		if ambiguous && (!errors.Is(err, failure) || calls != 1 || ok) || !ambiguous && (err != nil || !ok || calls != 2) {
			t.Error(ambiguous, calls, ok, err)
		}
	}
}
