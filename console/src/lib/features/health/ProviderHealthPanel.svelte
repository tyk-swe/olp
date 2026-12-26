<script lang="ts">
  import { resolve } from '$app/paths';
  import Button from '#lib/components/Button.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { getProvider, providerKeys } from '#lib/domain/providers/api.js';
  import { useQueryClient, type CreateQueryResult } from '@tanstack/svelte-query';
  import SelectField from '#lib/components/SelectField.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import type { ProviderHealth } from '#lib/features/health/api.js';
  import {
    isDegradedProvider,
    providerRequestsHref,
    runWithConcurrency,
    type ProviderCardBusy,
    type ProviderCardFeedback
  } from '#lib/features/health/providerActions.js';
  import { disableNotice, probeSummary } from '#lib/features/providers/providerReadiness.js';
  import {
    activateProvider,
    disableProvider,
    isProviderInUse,
    probeProvider
  } from '#lib/features/providers/providers.js';
  import { errorMessage } from '#lib/management/http.js';
  import { formatDate, stateLabel, stateTitle } from '#lib/format.js';
  import { healthTone } from '#lib/features/health/presentation.js';
  import { useRole } from '#lib/session/useRole.svelte.js';

  let {
    providers,
    windowMinutes = $bindable()
  }: { providers: CreateQueryResult<{ window_minutes: number; items: ProviderHealth[] }>; windowMinutes: number } =
    $props();

  const queryClient = useQueryClient();
  const access = useRole();
  const canManage = $derived(access.allows('POST /api/v1/providers'));
  const activeWindowMinutes = $derived(providers.data?.window_minutes ?? windowMinutes);
  const degradedProviders = $derived((providers.data?.items ?? []).filter(isDegradedProvider));

  let busyById = $state<Record<string, ProviderCardBusy | undefined>>({});
  let feedbackById = $state<Record<string, ProviderCardFeedback | undefined>>({});
  let testingDegraded = $state(false);

  $effect(() => {
    void access.user?.id;
    feedbackById = {};
  });

  // The backend accepts 1 through 1440 minutes; these are the operator-facing
  // windows worth one click.
  const windowOptions = [
    { minutes: 5, label: '5 minutes' },
    { minutes: 15, label: '15 minutes' },
    { minutes: 60, label: '1 hour' },
    { minutes: 1440, label: '24 hours' }
  ];

  function percent(success: number, total: number) {
    return total === 0 ? 'No traffic' : `${((success / total) * 100).toFixed(1)}%`;
  }

  function connectionTest(provider: ProviderHealth) {
    const status = provider.last_probe_status && stateTitle(provider.last_probe_status);
    return [status, provider.last_probe_detail].filter(Boolean).join(' · ') || 'No connection test recorded';
  }

  function setBusy(providerId: string, action?: ProviderCardBusy) {
    if (action) {
      busyById = { ...busyById, [providerId]: action };
    } else {
      const next = { ...busyById };
      delete next[providerId];
      busyById = next;
    }
  }

  function setFeedback(providerId: string, feedback?: ProviderCardFeedback) {
    if (feedback) {
      feedbackById = { ...feedbackById, [providerId]: feedback };
    } else {
      const next = { ...feedbackById };
      delete next[providerId];
      feedbackById = next;
    }
  }

  async function refreshProviderHealth() {
    await queryClient.invalidateQueries({ queryKey: ['health', 'providers'] });
    await providers.refetch();
  }

  async function refreshProviderState(providerId: string) {
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['health', 'providers'] }),
      queryClient.invalidateQueries({ queryKey: ['health', 'readiness'] }),
      queryClient.invalidateQueries({ queryKey: ['health', 'generations'] }),
      queryClient.invalidateQueries({ queryKey: providerKeys.summaries }),
      queryClient.invalidateQueries({ queryKey: providerKeys.detail(providerId) })
    ]);
    await providers.refetch();
  }

  async function probeSingle(provider: ProviderHealth) {
    if (busyById[provider.provider_id]) return;
    setBusy(provider.provider_id, 'probe');
    setFeedback(provider.provider_id, undefined);
    try {
      const detail = await getProvider(provider.provider_id);
      const { result } = await probeProvider(detail);
      if (result.succeeded) {
        setFeedback(provider.provider_id, {
          tone: 'success',
          message: `Connection succeeded: ${probeSummary(result)}`
        });
      } else {
        setFeedback(provider.provider_id, { tone: 'danger', message: `Connection test failed: ${result.detail}` });
      }
    } catch (error) {
      setFeedback(provider.provider_id, { tone: 'danger', message: errorMessage(error, 'Connection test failed.') });
    } finally {
      setBusy(provider.provider_id, undefined);
    }
  }

  async function testConnection(provider: ProviderHealth) {
    if (!canManage || busyById[provider.provider_id]) return;
    await probeSingle(provider);
    await refreshProviderHealth();
  }

  async function testDegraded() {
    if (!canManage || testingDegraded) return;
    const targets = [...degradedProviders];
    if (targets.length === 0) return;
    testingDegraded = true;
    try {
      await runWithConcurrency(targets, 3, async (provider) => {
        await probeSingle(provider);
      });
      await refreshProviderHealth();
    } finally {
      testingDegraded = false;
    }
  }

  async function disable(provider: ProviderHealth) {
    if (!canManage || busyById[provider.provider_id]) return;
    const confirmed = await confirmAction({
      title: `Disable ${provider.provider_name}?`,
      body: 'This provider stops serving traffic as soon as the next runtime generation is published.',
      confirmLabel: 'Disable',
      danger: true
    });
    if (!confirmed) return;
    setBusy(provider.provider_id, 'disable');
    setFeedback(provider.provider_id, undefined);
    try {
      const detail = await getProvider(provider.provider_id);
      const generation = await disableProvider({ id: detail.id, etag: detail.etag }, crypto.randomUUID());
      setFeedback(provider.provider_id, { tone: 'success', message: disableNotice(generation) });
      await refreshProviderState(provider.provider_id);
    } catch (error) {
      if (isProviderInUse(error)) {
        setFeedback(provider.provider_id, {
          tone: 'danger',
          message: errorMessage(error, 'This provider is still referenced by active routes.'),
          conflict: true
        });
      } else {
        setFeedback(provider.provider_id, {
          tone: 'danger',
          message: errorMessage(error, 'Could not disable this provider.')
        });
      }
    } finally {
      setBusy(provider.provider_id, undefined);
    }
  }

  async function reactivate(provider: ProviderHealth) {
    if (!canManage || busyById[provider.provider_id]) return;
    setBusy(provider.provider_id, 'activate');
    setFeedback(provider.provider_id, undefined);
    try {
      const detail = await getProvider(provider.provider_id);
      const generation = await activateProvider({ id: detail.id, etag: detail.etag }, crypto.randomUUID());
      setFeedback(provider.provider_id, { tone: 'success', message: `Activated in runtime generation ${generation}.` });
      await refreshProviderState(provider.provider_id);
    } catch (error) {
      setFeedback(provider.provider_id, {
        tone: 'danger',
        message: errorMessage(error, 'Could not reactivate this provider.')
      });
    } finally {
      setBusy(provider.provider_id, undefined);
    }
  }
</script>

{#snippet fact(term: string, value: string, at?: string | null)}
  <div>
    <dt>{term}</dt>
    <dd>
      {value}
      {#if at}<small>{formatDate(at)}</small>{/if}
    </dd>
  </div>
{/snippet}

<section class="section" aria-labelledby="providers-title">
  <div class="section-heading">
    <div>
      <h2 id="providers-title">Providers</h2>
      {#if providers.data}
        <p class="section-help">
          Last {providers.data.window_minutes}
          {providers.data.window_minutes === 1 ? 'minute' : 'minutes'}
        </p>
      {/if}
    </div>
    <div class="header-controls">
      <label class="window-select">
        Window
        <SelectField
          inline
          label="Window"
          bind:value={windowMinutes}
          options={windowOptions.map((option) => ({ value: option.minutes, label: option.label }))}
        />
      </label>
      {#if canManage}
        <Button
          variant="secondary"
          busy={testingDegraded}
          disabled={degradedProviders.length === 0 || testingDegraded}
          onclick={() => void testDegraded()}
        >
          {testingDegraded ? 'Testing degraded…' : 'Test degraded'}
        </Button>
      {/if}
    </div>
  </div>
  <QueryView
    query={providers}
    compact
    loading="Loading provider outcomes…"
    failure={errorMessage(providers.error, 'Provider outcomes are unavailable.')}
    updating={providers.isPlaceholderData}
    emptyWhen={providers.data?.items.length === 0}
  >
    {#snippet empty()}
      <EmptyState title="No providers yet">
        Provider health outcomes will appear here once at least one upstream provider is configured.
      </EmptyState>
    {/snippet}
    <div class="provider-grid stack" aria-busy={providers.isPlaceholderData || undefined}>
      {#each providers.data?.items ?? [] as provider (provider.provider_id)}
        {@const busy = busyById[provider.provider_id]}
        {@const feedback = feedbackById[provider.provider_id]}
        {@const providerHref = resolve(`providers/${provider.provider_id}`)}
        <article class="card provider-card">
          <div class="provider-body">
            <div class="provider-heading">
              <div class="provider-title">
                <h3>
                  <a class="provider-link" href={providerHref}>
                    {provider.provider_name}
                  </a>
                </h3>
                <p>
                  {stateLabel(provider.provider_kind)} · {stateTitle(provider.provider_state)}
                </p>
              </div>
              <StatusBadge tone={healthTone(provider.status)} label={stateTitle(provider.status)} />
            </div>
            <dl class="outcomes">
              {@render fact('Success rate', percent(provider.success_count, provider.attempt_count))}
              {@render fact(
                'Average latency',
                provider.average_latency_ms == null ? '—' : `${provider.average_latency_ms.toFixed(0)} ms`
              )}
              {@render fact('Rate limited', String(provider.rate_limit_count))}
              {@render fact('5xx / transport', `${provider.server_error_count} / ${provider.transport_error_count}`)}
            </dl>
            <dl class="activity">
              {#if provider.active_probe}
                {@render fact(
                  'Active health check',
                  `${stateTitle(provider.active_probe.status)} · ${provider.active_probe.model}`,
                  provider.active_probe.observed_at
                )}
              {/if}
              {@render fact('Last connection test', connectionTest(provider), provider.last_probe_at)}
              {@render fact(
                'Last live attempt',
                provider.last_attempt_at ? formatDate(provider.last_attempt_at) : 'No traffic in this window'
              )}
            </dl>
            {#if feedback}
              <div class="provider-feedback {feedback.tone}" role={feedback.tone === 'danger' ? 'alert' : 'status'}>
                <p>{feedback.message}</p>
                {#if feedback.conflict}
                  <a class="provider-link" href={providerHref}>
                    Open provider settings <span class="sr-only">for {provider.provider_name}</span>
                  </a>
                {/if}
              </div>
            {/if}
          </div>
          <div class="provider-footer">
            <div class="provider-actions">
              {#if canManage}
                <Button
                  small
                  variant="secondary"
                  busy={busy === 'probe'}
                  disabled={Boolean(busy)}
                  srContext={`for ${provider.provider_name}`}
                  onclick={() => void testConnection(provider)}
                >
                  {busy === 'probe' ? 'Testing…' : 'Test connection'}
                </Button>
              {/if}
              <a
                class="requests-link"
                href={providerRequestsHref(provider.provider_id, activeWindowMinutes, providers.dataUpdatedAt)}
                aria-label={`View requests for ${provider.provider_name}`}
              >
                View requests
              </a>
            </div>
            {#if canManage && provider.provider_state === 'active'}
              <Button
                small
                variant="danger"
                busy={busy === 'disable'}
                disabled={Boolean(busy)}
                srContext={provider.provider_name}
                onclick={() => void disable(provider)}
              >
                {busy === 'disable' ? 'Disabling…' : 'Disable'}
              </Button>
            {:else if canManage && provider.provider_state === 'disabled'}
              <Button
                small
                variant="primary"
                busy={busy === 'activate'}
                disabled={Boolean(busy)}
                srContext={provider.provider_name}
                onclick={() => void reactivate(provider)}
              >
                {busy === 'activate' ? 'Reactivating…' : 'Reactivate'}
              </Button>
            {/if}
          </div>
        </article>
      {/each}
    </div>
  </QueryView>
</section>

<style>
  .header-controls {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem;
  }
  .window-select {
    display: flex;
    flex: none;
    align-items: center;
    gap: 0.5rem;
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
  }
  .window-select :global(select) {
    width: auto;
  }
  .provider-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
  .provider-card {
    display: flex;
    flex-direction: column;
    justify-content: space-between;
    gap: 1rem;
    padding: var(--pad-card);
  }
  .provider-body {
    min-width: 0;
  }
  .provider-heading {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 1rem;
  }
  .provider-title {
    min-width: 0;
  }
  .provider-link {
    text-decoration: underline;
    text-decoration-color: var(--border-strong);
    text-underline-offset: 4px;
    overflow-wrap: anywhere;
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
  .provider-feedback {
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    justify-content: space-between;
    gap: 0.375rem 0.75rem;
    margin-top: 1rem;
    padding: 0.625rem 0.875rem;
    border-radius: var(--radius-field);
    font-size: var(--text-body-sm);
    line-height: 1.45;
    overflow-wrap: anywhere;
  }
  .provider-feedback p {
    margin: 0;
  }
  .provider-feedback.danger {
    background: var(--danger-soft);
    color: var(--danger);
  }
  .provider-feedback.success {
    background: var(--success-soft);
    color: var(--success);
  }
  .provider-feedback .provider-link {
    color: inherit;
    font-weight: 500;
    white-space: nowrap;
  }
  .provider-footer {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem 0.75rem;
    padding-top: 0.875rem;
    border-top: 1px solid var(--border-hairline);
  }
  .provider-actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.5rem 0.75rem;
    min-width: 0;
  }
  .requests-link {
    display: inline-flex;
    min-height: var(--control-height-sm);
    align-items: center;
    color: var(--foreground-muted);
    font-size: var(--text-control-sm);
    font-weight: 500;
    text-decoration: underline;
    text-decoration-color: var(--border-strong);
    text-underline-offset: 4px;
  }
  @media (hover: hover) {
    .provider-link:hover,
    .requests-link:hover {
      color: var(--foreground);
      text-decoration-color: currentColor;
    }
    .provider-feedback .provider-link:hover {
      color: inherit;
    }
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
  @media (forced-colors: active) {
    .provider-feedback {
      border: 1px solid CanvasText;
    }
  }
</style>
