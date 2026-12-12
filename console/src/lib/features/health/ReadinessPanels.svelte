<script lang="ts">
  import { resolve } from '$app/paths';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import QueryView from '#lib/components/QueryView.svelte';
  import type { Readiness } from '#lib/features/health/api.js';
  import { errorMessage } from '#lib/management/http.js';
  import type { UsageCompleteness } from '#lib/features/usage/usage.js';
  import { formatDate, formatInteger, stateTitle } from '#lib/format.js';
  import { healthTone } from '#lib/features/health/presentation.js';
  import { spoolUsage } from '#lib/features/health/spool.js';
  import {
    CHECKPOINT_STALE_SECONDS,
    ageStatus,
    oldestPendingStatus,
    reportedAgeStatus
  } from '#lib/features/health/staleness.js';

  function count(value: number | null | undefined): string {
    return value == null ? 'Unknown' : formatInteger(value);
  }

  let {
    readiness,
    observedAt,
    persistence
  }: { readiness: Readiness; observedAt: number; persistence: CreateQueryResult<UsageCompleteness> | null } = $props();

  const missingTasks = $derived(readiness.worker_tasks_stale == null);
  const unknownCheckpoints = $derived(
    missingTasks || (readiness.asynchronous_plane === 'unknown' && readiness.worker_tasks_stale === 0)
  );
  const missingConsumer = $derived(readiness.request_metadata_consumer_pending_events == null);

  // Ages are measured against the moment the snapshot arrived, so a paused tab
  // does not silently age every checkpoint past its threshold.
  const ages = $derived.by(() => {
    const now = observedAt || Date.now();
    return {
      planeProgress: ageStatus(readiness.asynchronous_plane_last_progress_at, now),
      metadataCheckpoint: reportedAgeStatus(readiness.request_metadata_consumer_heartbeat_age_seconds),
      metadataOldestPending: oldestPendingStatus(
        readiness.request_metadata_consumer_oldest_pending_at,
        readiness.request_metadata_consumer_oldest_pending_age_seconds,
        now
      )
    };
  });
</script>

<!-- Readiness fields are read by name. A field the backend adds later is
     carried by the response and simply not rendered until it is given a label
     here; nothing iterates the payload. -->
{#snippet fact(term: string, value: string, warn = false)}
  <div>
    <dt>{term}</dt>
    <dd class:warning-text={warn}>{value}</dd>
  </div>
{/snippet}

{#snippet timedFact(
  term: string,
  at: string | null | undefined,
  age: { seconds: number | null; label: string; stale: boolean },
  absent: string
)}
  <div>
    <dt>{term}</dt>
    <dd class:warning-text={age.stale}>
      {age.seconds === null ? absent : age.label}{#if at}<small>
          {formatDate(at)}
        </small>{/if}
    </dd>
  </div>
{/snippet}

{#snippet statusBadge(state: string | undefined)}
  <span class="badge {healthTone(state)}">{stateTitle(state)}</span>
{/snippet}

{#snippet dependency(name: string, state: string | undefined)}
  <article class="card metric-card">
    <p>{name}</p>
    <strong>{@render statusBadge(state)}</strong>
  </article>
{/snippet}

{#snippet heading(id: string, title: string, help: string, state: string | undefined)}
  <div class="section-heading">
    <div>
      <h2 {id}>{title}</h2>
      <p class="section-help">{help}</p>
    </div>
    {@render statusBadge(state)}
  </div>
{/snippet}

<section class="metric-grid" aria-label="Dependency readiness">
  {@render dependency('Gateway', readiness.status)}
  {@render dependency('PostgreSQL', readiness.database)}
  {@render dependency('Distributed limits', readiness.limits)}
  <article class="card metric-card">
    <p>Active generation</p>
    <strong>
      {readiness.generation == null ? '—' : `#${readiness.generation}`}
    </strong>
  </article>
</section>

<section class="section" aria-labelledby="plane-title">
  {@render heading(
    'plane-title',
    'Background workers',
    `Healthy means every fixed worker task, on any replica, has a current checkpoint and the request metadata queue is drained. Metadata and gateway epoch checkpoints go stale after ${CHECKPOINT_STALE_SECONDS} seconds, maintenance has a longer budget, and the stale task count covers every fixed task.`,
    readiness.asynchronous_plane
  )}
  <dl class="card facts">
    {@render fact(
      'Checkpoints',
      unknownCheckpoints ? 'Unknown' : readiness.asynchronous_plane_current ? 'Current' : 'Behind',
      !unknownCheckpoints && !readiness.asynchronous_plane_current
    )}
    {@render fact(
      'Queues',
      missingConsumer ? 'Unknown' : readiness.asynchronous_plane_drained ? 'Drained' : 'Not drained',
      !missingConsumer && !readiness.asynchronous_plane_drained
    )}
    {@render timedFact(
      'Last progress',
      readiness.asynchronous_plane_last_progress_at,
      ages.planeProgress,
      missingTasks ? 'Unknown' : 'No progress recorded'
    )}
    {@render fact(
      'Stale task checkpoints',
      count(readiness.worker_tasks_stale),
      (readiness.worker_tasks_stale ?? 0) > 0
    )}
    {@render fact(
      'Tasks that never reported',
      count(readiness.worker_tasks_unknown),
      (readiness.worker_tasks_unknown ?? 0) > 0
    )}
  </dl>
</section>

{#if persistence}
  <section class="section" aria-labelledby="persistence-title">
    <div class="section-heading">
      <div>
        <h2 id="persistence-title">Usage accounting</h2>
        <p class="section-help">
          Last 24 hours. Missing or uncertain metadata is reported, never silently counted as zero cost.
        </p>
      </div>
      {#if persistence.data && !persistence.isError}
        <span class="badge" class:success={persistence.data.complete} class:warning={!persistence.data.complete}>
          {persistence.data.complete ? 'Complete' : 'Needs attention'}
        </span>
      {/if}
    </div>
    <QueryView
      query={persistence}
      compact
      loading="Checking usage accounting…"
      failure={errorMessage(persistence.error, 'Usage accounting completeness is unavailable.')}
    >
      {#if persistence.data}
        <dl class="card facts">
          {@render fact(
            'Metadata gap events (lower bound)',
            formatInteger(persistence.data.request_metadata_gap_events)
          )}
          {@render fact(
            'Uncertain metadata epochs',
            formatInteger(persistence.data.uncertain_request_metadata_gap_count)
          )}
          {@render fact('Incomplete requests', formatInteger(persistence.data.incomplete_count))}
          {@render fact('Unpriced requests', formatInteger(persistence.data.unpriced_count))}
        </dl>
      {/if}
    </QueryView>
    <p class="section-link">
      <a class="table-link" href={resolve('usage')}> Open usage for priced totals and range coverage </a>
    </p>
  </section>
{/if}

<section class="section" aria-labelledby="metadata-title">
  {@render heading(
    'metadata-title',
    'Request metadata',
    'Counters that carry no request content. Reclaimed and duplicate events show recovery in progress, not necessarily an incident.',
    readiness.request_metadata_consumer
  )}
  <dl class="card facts">
    {@render fact(
      'Metadata completeness',
      readiness.request_metadata_complete ? 'Complete' : 'Incomplete',
      !readiness.request_metadata_complete
    )}
    {@render fact('Pending acknowledgements', count(readiness.request_metadata_consumer_pending_events))}
    {@render fact('Stream lag', count(readiness.request_metadata_consumer_lag_events))}
    {@render timedFact(
      'Oldest pending event',
      readiness.request_metadata_consumer_oldest_pending_at,
      ages.metadataOldestPending,
      missingConsumer ? 'Unknown' : 'None waiting'
    )}
    {@render timedFact(
      'Worker checkpoint',
      readiness.request_metadata_consumer_checked_at,
      ages.metadataCheckpoint,
      missingConsumer ? 'Unknown' : 'No checkpoint'
    )}
    {@render fact('Reclaimed events', count(readiness.request_metadata_reclaimed_events_total))}
    {@render fact('Recovered events', count(readiness.request_metadata_recovered_events_total))}
    {@render fact('Duplicate persistence', count(readiness.request_metadata_duplicate_persistence_total))}
    {@render fact('Open gateway epochs', count(readiness.request_metadata_gateway_open_epochs))}
    {@render fact(
      'Unresolved gateway epochs',
      count(readiness.request_metadata_gateway_unresolved_epochs),
      (readiness.request_metadata_gateway_unresolved_epochs ?? 0) > 0
    )}
    {@render fact(
      'Unresolved event lower bound',
      count(readiness.request_metadata_gateway_unresolved_event_lower_bound)
    )}
    {@render fact('Historical uncertain gaps', count(readiness.request_metadata_historical_uncertain_gaps))}
  </dl>
</section>

<section class="section" aria-labelledby="media-title">
  {@render heading(
    'media-title',
    'Media reconciliation',
    'Tracks asynchronous media jobs. A gap is a job whose upstream outcome could not be established.',
    readiness.media_reconciliation
  )}
  <dl class="card facts">
    {@render fact('Pending', count(readiness.media_reconciliation_pending))}
    {@render fact(
      'Stale',
      count(readiness.media_reconciliation_stale),
      (readiness.media_reconciliation_stale ?? 0) > 0
    )}
    {@render fact(
      'Failed',
      count(readiness.media_reconciliation_failed),
      (readiness.media_reconciliation_failed ?? 0) > 0
    )}
    {@render fact(
      'Recorded gaps',
      count(readiness.media_reconciliation_gaps_total),
      (readiness.media_reconciliation_gaps_total ?? 0) > 0
    )}
    {@render fact('Media spool', spoolUsage(readiness.media_spool_used_bytes, readiness.media_spool_capacity_bytes))}
  </dl>
  <p class="section-link">
    <a class="table-link" href={resolve('media-jobs')}>Open media jobs</a>
  </p>
</section>

<style>
  .section-help {
    max-width: 48rem;
  }
  .section-link {
    margin-top: 0.5rem;
    font-size: var(--text-body-sm);
  }
  .facts {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(11rem, 1fr));
    gap: 1rem;
    padding: var(--pad-card);
  }
  .facts div {
    min-width: 0;
  }
  dt,
  dd small {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  dd {
    overflow-wrap: anywhere;
    font-variant-numeric: tabular-nums;
  }
  dd small {
    display: block;
  }
  .warning-text {
    color: var(--warning);
  }
</style>
