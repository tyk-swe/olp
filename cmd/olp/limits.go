package main

import (
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/limits/debits"
	"github.com/tyk-swe/olp/internal/limits/fleet"
	"github.com/tyk-swe/olp/internal/limits/scripts"
)

type sharedLimits struct {
	Limiter *admission.Limiter
	Syncer  *debits.Syncer
	Fleet   *fleet.State
}

func newSharedLimits(client scripts.Commander, namespace string, store *debits.Store) (*sharedLimits, error) {
	runner, err := scripts.NewRunner(client, namespace)
	if err != nil {
		return nil, err
	}
	syncer := debits.NewSyncer(store, runner)
	return &sharedLimits{Limiter: admission.NewDurable(runner, syncer), Syncer: syncer, Fleet: fleet.New(runner)}, nil
}
