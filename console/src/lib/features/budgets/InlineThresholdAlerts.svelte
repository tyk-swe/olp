<script lang="ts">
  import { resolve } from '$app/paths';
  import Button from '#lib/components/Button.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import type { Destination } from '#lib/features/notifications/api.js';
  import { alertPeriodLabels, type InlineAlertRow, type InlineAlertRowError } from './inlineAlerts';

  let {
    rows = $bindable<InlineAlertRow[]>(),
    destinations,
    editable = true,
    busy = false,
    loading = false,
    unavailable = false,
    error,
    retrying = false,
    onRetry,
    rowErrors = {}
  }: {
    rows: InlineAlertRow[];
    destinations: readonly Destination[];
    editable?: boolean;
    busy?: boolean;
    loading?: boolean;
    unavailable?: boolean;
    error?: unknown;
    retrying?: boolean;
    onRetry?: () => Promise<unknown> | unknown;
    rowErrors?: Readonly<Record<string, InlineAlertRowError>>;
  } = $props();

  const id = $props.id();
  let nextKey = 0;
  let containerEl = $state<HTMLElement>();

  const destinationName = (destinationId: string) =>
    destinations.find((destination) => destination.id === destinationId)?.name ?? 'Unknown destination';

  function addAlert() {
    if (!editable || busy) return;
    nextKey += 1;
    const defaultDestination = destinations[0]?.id ?? '';
    rows = [
      ...rows,
      { key: `new-${id}-${nextKey}`, window_kind: 'month', threshold_percent: '80', destination_id: defaultDestination }
    ];
  }

  function removeAlert(key: string, index: number, origin?: Element | null) {
    if (!editable || busy) return;
    rows = rows.filter((row) => row.key !== key);
    void focusAfterRemoval({
      index,
      origin,
      getItems: () => containerEl?.querySelectorAll<HTMLButtonElement>('.remove-button'),
      fallback: () => containerEl?.querySelector<HTMLButtonElement>('[data-add-alert]')
    });
  }
</script>

<section class="inline-alerts" aria-labelledby={`${id}-heading`} bind:this={containerEl}>
  <div class="inline-alerts-header">
    <div>
      <h3 id={`${id}-heading`}>Threshold alerts</h3>
      <p class="section-help">
        Notify a configured destination when accrued spend reaches a percentage of the cap.
        {#if editable && !loading && !unavailable && destinations.length > 0}
          <a class="notifications-link" href={resolve('notifications')}>Manage destinations in Notifications</a>
        {/if}
      </p>
    </div>
    {#if editable && !loading && !unavailable}
      <Button small busy={false} data-add-alert disabled={busy || destinations.length === 0} onclick={addAlert}>
        + Add alert
      </Button>
    {/if}
  </div>

  {#if unavailable}
    <QueryError
      query={{ isError: true, error, isFetching: retrying, refetch: async () => onRetry?.() }}
      title="Threshold alerts couldn’t load"
      retryLabel="Retry alerts"
    />
  {:else if loading}
    <Skeleton label="Loading threshold alerts…" rows={2} />
  {:else}
    {#if !editable}
      <p class="section-help">Read-only: you do not have permission to modify notification rules for this scope.</p>
    {:else if destinations.length === 0}
      <p class="section-help">
        No notification destinations are configured for this scope.
        <a class="notifications-link" href={resolve('notifications')}>Create one in Notifications</a> to add threshold alerts.
      </p>
    {/if}

    {#if rows.length === 0}
      <p class="section-help empty-alerts">No threshold alerts configured.</p>
    {:else}
      <div class="alert-rows">
        {#each rows as row, index (row.key)}
          {@const err = rowErrors[row.key]}
          {@const errorId = `${id}-error-${row.key}`}
          <div class="alert-row" data-alert-row={index}>
            <div class="alert-field alert-period">
              <label for={`${id}-period-${row.key}`}>Period</label>
              {#if editable}
                <SelectField
                  inline
                  id={`${id}-period-${row.key}`}
                  label="Period"
                  disabled={busy}
                  options={alertPeriodLabels}
                  bind:value={row.window_kind}
                />
              {:else}
                <span class="readonly-value">{alertPeriodLabels[row.window_kind]}</span>
              {/if}
            </div>

            <div class="alert-field alert-threshold">
              <label for={`${id}-threshold-${row.key}`}>Threshold</label>
              {#if editable}
                <div class="percent-input">
                  <input
                    id={`${id}-threshold-${row.key}`}
                    inputmode="numeric"
                    placeholder="80"
                    disabled={busy}
                    aria-invalid={err?.threshold_percent || err?.duplicate || err?.save ? 'true' : undefined}
                    aria-describedby={err?.threshold_percent || err?.duplicate || err?.save ? errorId : undefined}
                    bind:value={row.threshold_percent}
                  />
                  <span class="percent-suffix" aria-hidden="true">%</span>
                </div>
              {:else}
                <span class="readonly-value">{row.threshold_percent}%</span>
              {/if}
            </div>

            <div class="alert-field alert-destination">
              <label for={`${id}-destination-${row.key}`}>Destination</label>
              {#if editable}
                <SelectField
                  inline
                  id={`${id}-destination-${row.key}`}
                  label="Destination"
                  disabled={busy}
                  aria-invalid={err?.destination_id || err?.duplicate ? 'true' : undefined}
                  options={[
                    { value: '', label: 'Choose a destination', disabled: true },
                    ...destinations.map((destination) => ({ value: destination.id, label: destination.name }))
                  ]}
                  aria-describedby={err?.destination_id || err?.duplicate ? errorId : undefined}
                  bind:value={row.destination_id}
                />
              {:else}
                <span class="readonly-value">{destinationName(row.destination_id)}</span>
              {/if}
            </div>

            {#if editable}
              <div class="alert-remove">
                <button
                  type="button"
                  class="remove-button"
                  aria-label={`Remove alert ${index + 1}`}
                  disabled={busy}
                  onclick={(event) => removeAlert(row.key, index, event.currentTarget)}
                >
                  ×
                </button>
              </div>
            {/if}

            <FieldError
              id={errorId}
              class="alert-row-error"
              message={err?.threshold_percent ?? err?.destination_id ?? err?.duplicate ?? err?.save}
            />
          </div>
        {/each}
      </div>
    {/if}
  {/if}
</section>

<style>
  .inline-alerts {
    border-top: 1px solid var(--border);
    padding-top: 1.25rem;
    margin-top: 0.25rem;
    display: flex;
    flex-direction: column;
    gap: 0.75rem;
  }

  .inline-alerts-header {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: 1rem;
    flex-wrap: wrap;
  }

  .inline-alerts-header h3 {
    margin: 0;
    font-size: 0.95rem;
    font-weight: 600;
  }

  .notifications-link {
    color: var(--foreground);
    text-decoration: underline;
    text-underline-offset: 0.15em;
  }

  .alert-rows {
    display: flex;
    flex-direction: column;
    gap: 0.65rem;
  }

  .alert-row {
    display: grid;
    grid-template-columns: minmax(6rem, 1fr) minmax(5.5rem, 0.85fr) minmax(9rem, 1.5fr) auto;
    gap: 0.75rem;
    align-items: end;
    padding: 0.65rem 0.75rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface-subtle, var(--surface));
  }

  .alert-field {
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
    min-width: 0;
  }

  .alert-field label {
    font-size: 0.78rem;
    font-weight: 500;
    color: var(--foreground-muted);
  }

  .percent-input {
    display: flex;
    align-items: center;
    position: relative;
  }

  .percent-input input {
    width: 100%;
    padding-right: 1.75rem;
  }

  .percent-suffix {
    position: absolute;
    right: 0.6rem;
    color: var(--foreground-muted);
    font-size: 0.85rem;
    pointer-events: none;
  }

  .readonly-value {
    padding: 0.4rem 0;
    font-size: 0.9rem;
  }

  .alert-remove {
    display: flex;
    align-items: center;
    padding-bottom: 0.15rem;
  }

  .remove-button {
    background: transparent;
    border: 1px solid transparent;
    border-radius: var(--radius-field);
    color: var(--foreground-muted);
    font-size: 1.15rem;
    line-height: 1;
    padding: 0.35rem 0.5rem;
    cursor: pointer;
  }

  .remove-button:hover:not(:disabled) {
    color: var(--danger, #c43b3b);
    border-color: var(--border);
  }

  .alert-row :global(.alert-row-error) {
    grid-column: 1 / -1;
    margin: 0;
  }

  .empty-alerts {
    margin: 0;
  }

  @media (max-width: 640px) {
    .alert-row {
      grid-template-columns: 1fr 1fr;
    }

    .alert-destination {
      grid-column: 1 / -1;
    }
  }
</style>
