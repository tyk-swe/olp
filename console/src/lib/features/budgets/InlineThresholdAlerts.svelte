<script lang="ts">
  import { resolve } from '$app/paths';
  import Button from '#lib/components/Button.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import type { Destination } from '#lib/features/notifications/api.js';
  import { alertPeriodLabels, type InlineAlertRow, type InlineAlertRowError } from './inlineAlerts';
  import type { InlineAlertsController } from './inlineAlerts.svelte.js';

  type StandaloneProps = {
    controller?: undefined;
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
  };

  type ControllerProps = {
    controller: InlineAlertsController;
    busy?: boolean;
    rows?: never;
    destinations?: never;
    editable?: never;
    loading?: never;
    unavailable?: never;
    error?: never;
    retrying?: never;
    onRetry?: never;
    rowErrors?: never;
  };

  let {
    controller,
    rows = $bindable<InlineAlertRow[]>([]),
    destinations = [],
    editable = true,
    busy = false,
    loading = false,
    unavailable = false,
    error,
    retrying = false,
    onRetry,
    rowErrors = {}
  }: StandaloneProps | ControllerProps = $props();

  const activeRows = $derived(controller ? controller.rows : rows);
  const activeDestinations = $derived(controller ? controller.scopedDestinations : destinations);
  const activeEditable = $derived(controller ? controller.canEdit : editable);
  const activeLoading = $derived(controller ? controller.loading : loading);
  const activeUnavailable = $derived(controller ? controller.unavailable : unavailable);
  const activeError = $derived(controller ? controller.loadError : error);
  const activeRetrying = $derived(controller ? controller.retrying : retrying);
  const activeRetry = $derived(controller ? controller.retry : onRetry);
  const activeRowErrors = $derived(controller ? controller.rowErrors : rowErrors);

  function setRows(next: InlineAlertRow[]) {
    if (controller) controller.rows = next;
    else rows = next;
  }

  const id = $props.id();
  let nextKey = 0;
  let containerEl = $state<HTMLElement>();

  const destinationName = (destinationId: string) =>
    activeDestinations.find((destination) => destination.id === destinationId)?.name ?? 'Unknown destination';

  function addAlert() {
    if (!activeEditable || busy) return;
    nextKey += 1;
    const defaultDestination = activeDestinations[0]?.id ?? '';
    setRows([
      ...activeRows,
      { key: `new-${id}-${nextKey}`, window_kind: 'month', threshold_percent: '80', destination_id: defaultDestination }
    ]);
  }

  function removeAlert(key: string, index: number, origin?: Element | null) {
    if (!activeEditable || busy) return;
    setRows(activeRows.filter((row) => row.key !== key));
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
        {#if activeEditable && !activeLoading && !activeUnavailable && activeDestinations.length > 0}
          <a class="notifications-link" href={resolve('notifications')}>Manage destinations in Notifications</a>
        {/if}
      </p>
    </div>
    {#if activeEditable && !activeLoading && !activeUnavailable}
      <Button small busy={false} data-add-alert disabled={busy || activeDestinations.length === 0} onclick={addAlert}>
        + Add alert
      </Button>
    {/if}
  </div>

  {#if activeUnavailable}
    <QueryError
      query={{ isError: true, error: activeError, isFetching: activeRetrying, refetch: async () => activeRetry?.() }}
      title="Threshold alerts couldn’t load"
      retryLabel="Retry alerts"
    />
  {:else if activeLoading}
    <Skeleton label="Loading threshold alerts…" rows={2} />
  {:else}
    {#if !activeEditable}
      <p class="section-help">Read-only: you do not have permission to modify notification rules for this scope.</p>
    {:else if activeDestinations.length === 0}
      <p class="section-help">
        No notification destinations are configured for this scope.
        <a class="notifications-link" href={resolve('notifications')}>Create one in Notifications</a> to add threshold alerts.
      </p>
    {/if}

    {#if activeRows.length === 0}
      <p class="section-help empty-alerts">No threshold alerts configured.</p>
    {:else}
      <div class="alert-rows">
        {#each activeRows as row, index (row.key)}
          {@const err = activeRowErrors[row.key]}
          {@const errorId = `${id}-error-${row.key}`}
          <div class="alert-row" data-alert-row={index}>
            <div class="alert-field alert-period">
              <FormField id={`${id}-period-${row.key}`} label="Period" compact hasControl={activeEditable}>
                {#snippet control(attributes)}
                  {#if activeEditable}
                    <SelectField
                      inline
                      {...attributes}
                      label="Period"
                      disabled={busy}
                      options={alertPeriodLabels}
                      bind:value={row.window_kind}
                    />
                  {:else}
                    <span class="readonly-value">{alertPeriodLabels[row.window_kind]}</span>
                  {/if}
                {/snippet}
              </FormField>
            </div>

            <div class="alert-field alert-threshold">
              <FormField
                id={`${id}-threshold-${row.key}`}
                label="Threshold"
                compact
                hasControl={activeEditable}
                unit={activeEditable ? '%' : undefined}
                unitLabel={activeEditable ? 'percent' : undefined}
                externalErrorId={err?.threshold_percent || err?.duplicate || err?.save ? errorId : undefined}
              >
                {#snippet control(attributes)}
                  {#if activeEditable}
                    <input
                      {...attributes}
                      inputmode="numeric"
                      placeholder="80"
                      disabled={busy}
                      bind:value={row.threshold_percent}
                    />
                  {:else}
                    <span class="readonly-value">{row.threshold_percent}%</span>
                  {/if}
                {/snippet}
              </FormField>
            </div>

            <div class="alert-field alert-destination">
              <FormField
                id={`${id}-destination-${row.key}`}
                label="Destination"
                compact
                hasControl={activeEditable}
                externalErrorId={err?.destination_id || err?.duplicate ? errorId : undefined}
              >
                {#snippet control(attributes)}
                  {#if activeEditable}
                    <SelectField
                      inline
                      {...attributes}
                      label="Destination"
                      disabled={busy}
                      options={[
                        { value: '', label: 'Choose a destination', disabled: true },
                        ...activeDestinations.map((destination) => ({ value: destination.id, label: destination.name }))
                      ]}
                      bind:value={row.destination_id}
                    />
                  {:else}
                    <span class="readonly-value">{destinationName(row.destination_id)}</span>
                  {/if}
                {/snippet}
              </FormField>
            </div>

            {#if activeEditable}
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
    min-width: 0;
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
