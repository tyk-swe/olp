package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/tyk-swe/olp/internal/limits/admission"
	"github.com/tyk-swe/olp/internal/limits/debits"
	"github.com/tyk-swe/olp/internal/limits/fleet"
	"github.com/tyk-swe/olp/internal/limits/scripts"
	"github.com/tyk-swe/olp/internal/platform/coordination"
	"github.com/tyk-swe/olp/internal/platform/database"
)

type datastores struct {
	pool         *pgxpool.Pool
	readPool     *pgxpool.Pool
	installation string
	prefix       string
	debitStore   *debits.Store

	// These are absent when the installation runs without Valkey.
	vk      *coordination.Client
	limiter *admission.Limiter
	syncer  *debits.Syncer
	fleet   *fleet.State
	outage  *admission.OutagePolicyWatcher
}

func openDatastores(startup context.Context, c Config, pgConfig *pgxpool.Config, openValkey func(context.Context) (*coordination.Client, error), life *lifecycle, log *slog.Logger) (datastores, error) {
	var stores datastores
	pool, err := database.Open(startup, pgConfig)
	if err != nil {
		return datastores{}, err
	}
	stores.pool = pool
	life.addResource("PostgreSQL", func(context.Context) error { pool.Close(); return nil })
	if c.Database.ReadURL != "" && (c.Mode.Inference() || c.Mode == Worker) {
		readConfig, err := database.Configuration(c.Database.ReadURL, c.Database.MaxConnections, c.Timeouts.Request)
		if err != nil {
			return datastores{}, errors.New("invalid OLP_DATABASE_READ_URL")
		}
		readPool, err := database.Open(startup, readConfig)
		if err != nil {
			return datastores{}, fmt.Errorf("runtime read database: %w", err)
		}
		stores.readPool = readPool
		life.addResource("runtime read PostgreSQL", func(context.Context) error { readPool.Close(); return nil })
	}
	installation, err := database.Installation(startup, pool)
	if err != nil {
		return datastores{}, err
	}
	stores.installation = installation
	if stores.readPool != nil {
		readInstallation, err := database.Installation(startup, stores.readPool)
		if err != nil {
			return datastores{}, errors.New("runtime read database is not initialized at the current schema")
		}
		if readInstallation != installation {
			return datastores{}, errors.New("runtime read database belongs to another installation")
		}
	}
	// Shared state comes up before anything that admits or accounts for
	// traffic, because both the gateway and the console are told at
	// composition time whether this installation has a limiter at all.
	stores.prefix = coordination.Namespace(installation)
	stores.debitStore = debits.NewStore(pool)
	if openValkey != nil {
		vk, err := openValkey(startup)
		if err != nil {
			return datastores{}, err
		}
		stores.vk = vk
		life.addResource("Valkey", func(context.Context) error { vk.Close(); return nil })
		runner, err := scripts.NewRunner(vk, stores.prefix+"limits")
		if err != nil {
			return datastores{}, err
		}
		stores.syncer = debits.NewSyncer(stores.debitStore, runner)
		stores.limiter = admission.NewDurable(runner, stores.syncer)
		stores.fleet = fleet.New(runner)
		if c.Mode.Inference() {
			outage, err := admission.NewOutagePolicyWatcher(startup, pool, log)
			if err != nil {
				return datastores{}, err
			}
			stores.outage = outage
		}
	}
	return stores, nil
}
