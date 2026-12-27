package fleet

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/tyk-swe/olp/internal/limits/scripts"
)

type fakeCommander struct {
	commands [][]string
	reply    func([]string) (any, error)
}

func (f *fakeCommander) Do(_ context.Context, args ...string) (any, error) {
	f.commands = append(f.commands, slices.Clone(args))
	if f.reply != nil {
		return f.reply(args)
	}
	return nil, nil
}

func (f *fakeCommander) Pipeline(_ context.Context, _ ...[]string) ([]any, error) {
	return nil, nil
}

func TestCooldownsParsesRESP3NestedAndRESP2FlatReplies(t *testing.T) {
	now := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	future := now.Add(30 * time.Second)
	future2 := now.Add(45 * time.Second)

	t.Run("RESP3 nested odd length with float64 score", func(t *testing.T) {
		cmd := &fakeCommander{reply: func(args []string) (any, error) {
			if args[0] == "ZRANGEBYSCORE" {
				return []any{[]any{"slot:a", float64(future.UnixMilli())}}, nil
			}
			return int64(0), nil
		}}
		runner, err := scripts.NewRunner(cmd, "test")
		if err != nil {
			t.Fatal(err)
		}
		got, err := New(runner).Cooldowns(t.Context(), now)
		if err != nil {
			t.Fatalf("Cooldowns: %v", err)
		}
		if !got["slot:a"].Equal(future) || len(got) != 1 {
			t.Fatalf("got = %v, want slot:a=%v", got, future)
		}
	})

	t.Run("RESP2 flat string pairs", func(t *testing.T) {
		cmd := &fakeCommander{reply: func(args []string) (any, error) {
			if args[0] == "ZRANGEBYSCORE" {
				return []any{
					"slot:a", strconv.FormatInt(future.UnixMilli(), 10),
					"slot:b", strconv.FormatInt(future2.UnixMilli(), 10),
				}, nil
			}
			return int64(0), nil
		}}
		runner, err := scripts.NewRunner(cmd, "test")
		if err != nil {
			t.Fatal(err)
		}
		got, err := New(runner).Cooldowns(t.Context(), now)
		if err != nil {
			t.Fatalf("Cooldowns: %v", err)
		}
		if !got["slot:a"].Equal(future) || !got["slot:b"].Equal(future2) || len(got) != 2 {
			t.Fatalf("got = %v, want slot:a=%v slot:b=%v", got, future, future2)
		}
	})

	t.Run("PublishCooldown uses ZADD GT and ZREM on clear", func(t *testing.T) {
		cmd := &fakeCommander{}
		runner, err := scripts.NewRunner(cmd, "test")
		if err != nil {
			t.Fatal(err)
		}
		state := New(runner)
		if err := state.PublishCooldown(t.Context(), "slot:a", future); err != nil {
			t.Fatalf("PublishCooldown set: %v", err)
		}
		if err := state.PublishCooldown(t.Context(), "slot:a", time.Time{}); err != nil {
			t.Fatalf("PublishCooldown clear: %v", err)
		}
		if len(cmd.commands) != 3 || cmd.commands[0][0] != "ZADD" || cmd.commands[0][2] != "GT" || cmd.commands[2][0] != "ZREM" {
			t.Fatalf("unexpected commands: %v", cmd.commands)
		}
	})
}

func TestClearProviderCooldowns(t *testing.T) {
	now := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	future := now.Add(30 * time.Second)
	providerA := "11111111-1111-1111-1111-111111111111"
	providerB := "22222222-2222-2222-2222-222222222222"
	cred1 := "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
	cred2 := "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"
	slotID := "cccccccc-cccc-cccc-cccc-cccccccccccc"

	scopeA1 := CredentialScope(providerA, &cred1, 0)
	scopeA2 := CredentialScope(providerA, &cred2, 2)
	scopeB := CredentialScope(providerB, &cred1, 0)
	slotScope := SlotScope(slotID)

	t.Run("removes only target provider credential scopes", func(t *testing.T) {
		cmd := &fakeCommander{reply: func(args []string) (any, error) {
			if args[0] == "ZRANGEBYSCORE" {
				return []any{
					scopeA2, strconv.FormatInt(future.UnixMilli(), 10),
					scopeB, strconv.FormatInt(future.UnixMilli(), 10),
					slotScope, strconv.FormatInt(future.UnixMilli(), 10),
					scopeA1, strconv.FormatInt(future.UnixMilli(), 10),
				}, nil
			}
			return int64(1), nil
		}}
		runner, err := scripts.NewRunner(cmd, "test")
		if err != nil {
			t.Fatal(err)
		}
		state := New(runner)
		if err := state.ClearProviderCooldowns(t.Context(), providerA, now); err != nil {
			t.Fatalf("ClearProviderCooldowns: %v", err)
		}
		// Expect ZREMRANGEBYSCORE, ZRANGEBYSCORE, then DEL+ZREM for scopeA1 and scopeA2 (sorted).
		if len(cmd.commands) != 6 {
			t.Fatalf("got %d commands %v, want 6", len(cmd.commands), cmd.commands)
		}
		if cmd.commands[2][0] != "DEL" || cmd.commands[2][1] != state.cooldownKey(scopeA1) {
			t.Fatalf("cmd[2] = %v, want DEL %s", cmd.commands[2], state.cooldownKey(scopeA1))
		}
		if cmd.commands[3][0] != "ZREM" || cmd.commands[3][2] != scopeA1 {
			t.Fatalf("cmd[3] = %v, want ZREM ... %s", cmd.commands[3], scopeA1)
		}
		if cmd.commands[4][0] != "DEL" || cmd.commands[4][1] != state.cooldownKey(scopeA2) {
			t.Fatalf("cmd[4] = %v, want DEL %s", cmd.commands[4], state.cooldownKey(scopeA2))
		}
		if cmd.commands[5][0] != "ZREM" || cmd.commands[5][2] != scopeA2 {
			t.Fatalf("cmd[5] = %v, want ZREM ... %s", cmd.commands[5], scopeA2)
		}
	})

	t.Run("no matching scopes is idempotent", func(t *testing.T) {
		cmd := &fakeCommander{reply: func(args []string) (any, error) {
			if args[0] == "ZRANGEBYSCORE" {
				return []any{scopeB, strconv.FormatInt(future.UnixMilli(), 10)}, nil
			}
			return int64(0), nil
		}}
		runner, err := scripts.NewRunner(cmd, "test")
		if err != nil {
			t.Fatal(err)
		}
		if err := New(runner).ClearProviderCooldowns(t.Context(), providerA, now); err != nil {
			t.Fatalf("ClearProviderCooldowns: %v", err)
		}
		if len(cmd.commands) != 2 {
			t.Fatalf("expected only ZREMRANGEBYSCORE and ZRANGEBYSCORE, got %v", cmd.commands)
		}
	})

	t.Run("PublishCircuit with zero timestamp deletes hash field", func(t *testing.T) {
		cmd := &fakeCommander{}
		runner, err := scripts.NewRunner(cmd, "test")
		if err != nil {
			t.Fatal(err)
		}
		state := New(runner)
		if err := state.PublishCircuit(t.Context(), providerA, time.Time{}); err != nil {
			t.Fatalf("PublishCircuit clear: %v", err)
		}
		if len(cmd.commands) != 1 || cmd.commands[0][0] != "HDEL" || cmd.commands[0][2] != providerA {
			t.Fatalf("unexpected commands: %v", cmd.commands)
		}
	})
}
