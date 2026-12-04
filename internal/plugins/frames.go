package plugins

import (
	"context"
	"errors"

	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
)

type stack struct {
	used, limit uint64
}

type stackKey struct{}

var errStackExhausted = errors.New("stack limit exhausted")

type frames declarations

func (f frames) NewFunctionListener(definition api.FunctionDefinition) experimental.FunctionListener {
	if _, _, imported := definition.Import(); imported {
		return nil
	}
	return frame(f.frames[definition.Index()-f.imported])
}

type frame uint64

func (f frame) Before(ctx context.Context, _ api.Module, _ api.FunctionDefinition, _ []uint64, _ experimental.StackIterator) {
	s, _ := ctx.Value(stackKey{}).(*stack)
	if s == nil {
		return
	}
	if s.used += uint64(f); s.used > s.limit {
		panic(errStackExhausted)
	}
}

func (f frame) After(ctx context.Context, _ api.Module, _ api.FunctionDefinition, _ []uint64) {
	if s, _ := ctx.Value(stackKey{}).(*stack); s != nil {
		s.used -= uint64(f)
	}
}

func (frame) Abort(context.Context, api.Module, api.FunctionDefinition, error) {}
