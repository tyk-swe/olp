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
