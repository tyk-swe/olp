package sessions

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tyk-swe/olp/internal/identity/authority"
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

func TestSessionAccessDecodingAndBindingIsolation(t *testing.T) {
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
	fields := []any{
		"initialized", "0",
		"installation_id", binding.installationID,
		"project_id", binding.ProjectID(),
		"principal_digest", binding.scope(),
		"protocol", record.Protocol,
		"toolset_id", record.ToolsetID,
		"toolset_revision_id", record.ToolsetRevisionID,
		"release_id", record.ReleaseID,
		"cert:a", string(Certified),
		"cert:b", string(Drifted),
	}
	store := sessionStore(t, func(...string) (any, error) { return fields, nil })
	got, ok, err := store.Access(t.Context(), id, binding)
	if err != nil || !ok || !reflect.DeepEqual(got, record) || got.Certification("missing") != Invalid || got.Binding.ProjectID() != "project" {
		t.Fatal(got, ok, err)
	}
	if _, found, err := sessionStore(t, func(...string) (any, error) { return nil, nil }).Access(t.Context(), id, binding); err != nil || found {
		t.Fatalf("nil reply = found:%v err:%v, want false nil", found, err)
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
		if err := store.Initialize(ctx, "id", Binding{}); !errors.Is(err, tc.err) {
			t.Error(tc, err)
		}
	}
}
