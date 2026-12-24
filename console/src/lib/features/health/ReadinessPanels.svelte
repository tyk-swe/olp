<script lang="ts">
  import { resolve } from '$app/paths';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import QueryView from '#lib/components/QueryView.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import type { Readiness } from '#lib/features/health/api.js';
  import { errorMessage } from '#lib/management/http.js';
  import type { UsageCompleteness } from '#lib/features/usage/usage.js';
  import { SECTION_COPY } from '#lib/copy/glossary.js';
  import { formatBytes, formatDate, formatInteger, stateTitle } from '#lib/format.js';
  import { healthTone } from '#lib/features/health/presentation.js';
  import { ageStatus, oldestPendingStatus, reportedAgeStatus } from '#lib/features/health/staleness.js';

  /**
   * Both spool figures come from the same readiness read, so either one being
   * absent means the volume could not be measured at all — reported as unmeasured
   * rather than as an empty or full disk.
   */
  function spoolUsage(used?: number | null, capacity?: number | null): string {
    if (used === null || used === undefined || capacity === null || capacity === undefined) {
      return '—';
    }
    // A spool with no capacity is a configuration state, not a division to
    // attempt; the share would be Infinity or NaN.
    const share = capacity === 0 ? 'no capacity' : `${((used / capacity) * 100).toFixed(1)}%`;
    return `${formatBytes(used)} of ${formatBytes(capacity)} (${share})`;
  }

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
  <StatusBadge tone={healthTone(state)} label={stateTitle(state)} />
{/snippet}

{#snippet dependency(name: string, state: string | undefined)}
  <article class="card metric-card">
    <p>{name}</p>
    <strong>{@render statusBadge(state)}</strong>
  </article>
{/snippet}

{#snippet heading(id: string, title: string, state: string | undefined)}
  <div class="section-heading">
    <h2 {id}>{title}</h2>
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
  {@render heading('plane-title', 'Background workers', readiness.asynchronous_plane)}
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
        <p class="section-help">Last 24 hours</p>
      </div>
      {#if persistence.data && !persistence.isError}
        <StatusBadge
          tone={persistence.data.complete ? 'success' : 'warning'}
          label={persistence.data.complete ? 'Complete' : 'Needs attention'}
        />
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
            SECTION_COPY.gatewayRestarts.uncertainRestartsLabel,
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
  {@render heading('metadata-title', 'Request metadata', readiness.request_metadata_consumer)}
  <dl class="card facts">
    {@render fact(
      'Metadata completeness',
      readiness.request_metadata_complete ? 'Complete' : 'Incomplete',
      !readiness.request_metadata_complete
    )}
    {@render fact(
      'Cost admission accounting',
      stateTitle(readiness.cost_admission),
      !['ready', 'not_configured'].includes(readiness.cost_admission)
    )}
    {#if readiness.cost_gap_until && readiness.cost_gap_window}
      {@render fact('Affected budget window', stateTitle(readiness.cost_gap_window))}
      {@render fact('Window ends', formatDate(readiness.cost_gap_until))}
    {/if}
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
    {@render fact(
      SECTION_COPY.gatewayRestarts.activeInstancesLabel,
      count(readiness.request_metadata_gateway_open_epochs)
    )}
    {@render fact(
      SECTION_COPY.gatewayRestarts.unreviewedRestartsLabel,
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
  {@render heading('media-title', 'Media reconciliation', readiness.media_reconciliation)}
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
