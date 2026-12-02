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
