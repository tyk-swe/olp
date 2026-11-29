<script lang="ts">
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import type { ProviderHealth } from '#lib/features/health/api.js';
  import { errorMessage } from '#lib/management/http.js';
  import { formatDate, stateLabel, stateTitle } from '#lib/format.js';
  import { healthTone } from '#lib/features/health/presentation.js';

  let {
    providers,
    windowMinutes = $bindable()
  }: {
    providers: CreateQueryResult<{
      window_minutes: number;
      items: ProviderHealth[];
    }>;
    windowMinutes: number;
  } = $props();

  // The backend accepts 1 through 1440 minutes; these are the operator-facing
  // windows worth one click.
  const windowOptions = [
    { minutes: 5, label: '5 minutes' },
    { minutes: 15, label: '15 minutes' },
    { minutes: 60, label: '1 hour' },
    { minutes: 1440, label: '24 hours' }
  ];

  function percent(success: number, total: number) {
    return total === 0
      ? 'No traffic'
      : `${((success / total) * 100).toFixed(1)}%`;
  }
</script>

<section class="section" aria-labelledby="providers-title">
  <div class="section-heading">
    <div>
      <h2 id="providers-title">Providers</h2>
      {#if providers.data}
        <p class="section-help">
          Last {providers.data.window_minutes}
          {providers.data.window_minutes === 1 ? 'minute' : 'minutes'}. Probe
          failures are counted apart from gateway admission failures.
        </p>
      {/if}
    </div>
    <label class="window-select">
      Window
      <select bind:value={windowMinutes}>
        {#each windowOptions as option (option.minutes)}<option
            value={option.minutes}
          >
            {option.label}
          </option>{/each}
      </select>
    </label>
  </div>
  <QueryView
    query={providers}
    compact
    loading="Loading provider outcomes…"
    failure={errorMessage(
      providers.error,
      'Provider outcomes are unavailable.'
    )}
    updating={providers.isPlaceholderData}
    emptyWhen={providers.data?.items.length === 0}
  >
    {#snippet empty()}
      <EmptyState title="No providers yet">
        Health appears here once a provider is connected.
      </EmptyState>
    {/snippet}
    <div
      class="provider-grid"
      aria-busy={providers.isPlaceholderData || undefined}
    >
      {#each providers.data?.items ?? [] as provider (provider.provider_id)}
        <article class="card provider-card">
          <div class="provider-heading">
            <div>
              <h3>{provider.provider_name}</h3>
              <p>
                {stateLabel(provider.provider_kind)} · {stateTitle(
                  provider.provider_state
                )}
              </p>
            </div>
            <span class="badge {healthTone(provider.status)}">
              {stateTitle(provider.status)}
            </span>
          </div>
          <dl class="outcomes">
            <div>
              <dt>Success rate</dt>
              <dd>
                {percent(provider.success_count, provider.attempt_count)}
              </dd>
            </div>
            <div>
              <dt>Average latency</dt>
              <dd>
                {provider.average_latency_ms == null
                  ? '—'
                  : `${provider.average_latency_ms.toFixed(0)} ms`}
              </dd>
            </div>
            <div>
              <dt>Rate limited</dt>
              <dd>{provider.rate_limit_count}</dd>
            </div>
            <div>
              <dt>5xx / transport</dt>
              <dd>
                {provider.server_error_count} / {provider.transport_error_count}
              </dd>
            </div>
          </dl>
          <dl class="activity">
            <div>
              <dt>Last probe</dt>
              <dd>
                {provider.last_probe_detail ??
                  (provider.last_probe_status
                    ? stateTitle(provider.last_probe_status)
                    : 'Not probed')}
                {#if provider.last_probe_at}<small>
                    {formatDate(provider.last_probe_at)}
                  </small>{/if}
              </dd>
            </div>
            <div>
              <dt>Last live attempt</dt>
              <dd>
                {provider.last_attempt_at
                  ? formatDate(provider.last_attempt_at)
                  : 'No traffic in this window'}
              </dd>
            </div>
          </dl>
        </article>
      {/each}
    </div>
  </QueryView>
</section>

<style>
  .window-select {
    display: flex;
    flex: none;
    align-items: center;
    gap: 0.5rem;
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
  }
  .window-select select {
    width: auto;
  }
  .provider-grid {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: var(--space);
  }
  .provider-card {
    padding: var(--pad-card);
  }
  .provider-heading {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 1rem;
  }
  .provider-heading p,
  dt,
  small {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  dl {
    display: grid;
    gap: 0.75rem;
    margin-top: 1rem;
  }
  .outcomes {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
  dd {
    overflow-wrap: anywhere;
    font-variant-numeric: tabular-nums;
  }
  small {
    display: block;
  }
  .activity {
    padding-top: 1rem;
    border-top: 1px solid var(--border-hairline);
    font-size: var(--text-body-sm);
  }
  @media (max-width: 64rem) {
    .provider-grid {
      grid-template-columns: 1fr;
    }
  }
  @media (max-width: 40rem) {
    .outcomes {
      grid-template-columns: 1fr;
    }
  }
</style>
