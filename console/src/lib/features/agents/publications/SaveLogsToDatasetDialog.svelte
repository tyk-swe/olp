<script lang="ts">
  import { tick } from 'svelte';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import type { RequestFilters } from '#lib/domain/requests/api.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { errorMessage } from '#lib/management/http.js';
  import DatasetTargetFields from './DatasetTargetFields.svelte';
  import { DatasetTarget } from './datasetTarget.svelte.js';
  import {
    importEvalDatasetItemsFromLogs,
    type EvalDatasetImportFromLogsResponse,
    type EvalDatasetLogFilters
  } from './evalApi.js';

  let {
    filters,
    onSaved,
    onClose
  }: {
    filters: Omit<RequestFilters, 'cursor' | 'limit'>;
    onSaved?: (result: EvalDatasetImportFromLogsResponse) => void;
    onClose: () => void;
  } = $props();

  let maxItems = $state('50');
  let maxItemsError = $state('');
  let saving = $state(false);
  let saved = $state(false);
  let error = $state('');
  let zeroSaveWarning = $state('');

  const target = new DatasetTarget(
    'logs',
    () => filters.project_id,
    (message) => (error = message)
  );
  const canSubmit = $derived(!saving && !target.loading && !target.loadError);
  const isDirty = $derived(!saved && (Boolean(target.newDatasetName.trim()) || maxItems !== '50'));

  $effect(() => {
    void target.selectedDatasetId;
    zeroSaveWarning = '';
  });

  function toLogFilters(applied: Omit<RequestFilters, 'cursor' | 'limit'>): EvalDatasetLogFilters {
    const out: EvalDatasetLogFilters = {};
    if (applied.route) out.route = applied.route;
    if (applied.guardrail_id) out.guardrail_id = applied.guardrail_id;
    if (applied.guardrail_outcome) out.guardrail_outcome = applied.guardrail_outcome;
    if (applied.provider_id) out.provider_id = applied.provider_id;
    if (applied.model) out.model = applied.model;
    if (applied.api_key_id) out.api_key_id = applied.api_key_id;
    if (applied.project_id) out.project_id = applied.project_id;
    if (applied.operation) out.operation = applied.operation;
    if (applied.status_code !== undefined) out.status_code = applied.status_code;
    if (applied.status_class) out.status_class = applied.status_class;
    if (applied.cache_result) out.cache_result = applied.cache_result;
    if (applied.trace_id) out.trace_id = applied.trace_id;
    if (applied.request_id) out.request_id = applied.request_id;
    if (applied.error_class) out.error_class = applied.error_class;
    if (applied.attribution_key) out.attribution_key = applied.attribution_key;
    if (applied.attribution_value) out.attribution_value = applied.attribution_value;
    if (applied.attribution?.length) out.attribution = applied.attribution;
    if (applied.attribution_match) out.attribution_match = applied.attribution_match;
    if (applied.session_id) out.session_id = applied.session_id;
    if (applied.started_after) out.started_after = applied.started_after;
    if (applied.started_before) out.started_before = applied.started_before;
    if (applied.has_feedback !== undefined) out.has_feedback = applied.has_feedback;
    if (applied.feedback_min !== undefined) out.feedback_min = applied.feedback_min;
    if (applied.feedback_max !== undefined) out.feedback_max = applied.feedback_max;
    if (applied.search) out.search = applied.search;
    if (applied.has_payload !== undefined) out.has_payload = applied.has_payload;
    return out;
  }

  function summarizeLogFilters(active: EvalDatasetLogFilters): Array<{ key: string; label: string }> {
    const chips: Array<{ key: string; label: string }> = [];
    if (active.project_id) chips.push({ key: 'project_id', label: `Project: ${active.project_id}` });
    if (active.route) chips.push({ key: 'route', label: `Route: ${active.route}` });
    if (active.provider_id) chips.push({ key: 'provider_id', label: `Provider: ${active.provider_id}` });
    if (active.model) chips.push({ key: 'model', label: `Model: ${active.model}` });
    if (active.api_key_id) chips.push({ key: 'api_key_id', label: `API key: ${active.api_key_id}` });
    if (active.operation) chips.push({ key: 'operation', label: `Operation: ${active.operation}` });
    if (active.status_code !== undefined)
      chips.push({ key: 'status_code', label: `Status code: ${active.status_code}` });
    if (active.status_class) chips.push({ key: 'status_class', label: `Status: ${active.status_class}` });
    if (active.cache_result) chips.push({ key: 'cache_result', label: `Cache: ${active.cache_result}` });
    if (active.guardrail_id) chips.push({ key: 'guardrail_id', label: `Guardrail: ${active.guardrail_id}` });
    if (active.guardrail_outcome) {
      chips.push({ key: 'guardrail_outcome', label: `Guardrail outcome: ${active.guardrail_outcome}` });
    }
    if (active.trace_id) chips.push({ key: 'trace_id', label: `Trace: ${active.trace_id}` });
    if (active.request_id) chips.push({ key: 'request_id', label: `Request: ${active.request_id}` });
    if (active.error_class) chips.push({ key: 'error_class', label: `Error class: ${active.error_class}` });
    if (active.session_id) chips.push({ key: 'session_id', label: `Session: ${active.session_id}` });
    if (active.attribution_key)
      chips.push({ key: 'attribution_key', label: `Attribution key: ${active.attribution_key}` });
    if (active.attribution_value) {
      chips.push({ key: 'attribution_value', label: `Attribution value: ${active.attribution_value}` });
    }
    if (active.attribution?.length) {
      for (const [index, entry] of active.attribution.entries()) {
        chips.push({ key: `attribution-${index}`, label: `Attribution: ${entry}` });
      }
    }
    if (active.attribution_match) {
      chips.push({ key: 'attribution_match', label: `Attribution match: ${active.attribution_match}` });
    }
    if (active.started_after) chips.push({ key: 'started_after', label: `Started after: ${active.started_after}` });
    if (active.started_before) chips.push({ key: 'started_before', label: `Started before: ${active.started_before}` });
    if (active.has_feedback !== undefined) {
      chips.push({
        key: 'has_feedback',
        label: `Feedback: ${active.has_feedback ? 'with feedback' : 'without feedback'}`
      });
    }
    if (active.feedback_min !== undefined) {
      chips.push({ key: 'feedback_min', label: `Feedback min: ${active.feedback_min}` });
    }
    if (active.feedback_max !== undefined) {
      chips.push({ key: 'feedback_max', label: `Feedback max: ${active.feedback_max}` });
    }
    if (active.search) chips.push({ key: 'search', label: `Search: ${active.search}` });
    if (active.has_payload !== undefined) {
      chips.push({ key: 'has_payload', label: `Payload: ${active.has_payload ? 'with payload' : 'without payload'}` });
    }
    return chips;
  }

  const activeLogFilters = $derived(toLogFilters(filters));
  const activeFilterChips = $derived(summarizeLogFilters(activeLogFilters));

  async function handleSubmit(event: SubmitEvent & { currentTarget: HTMLFormElement }, close: () => void) {
    event.preventDefault();
    if (!canSubmit) return;
    const form = event.currentTarget;
    error = '';
    zeroSaveWarning = '';
    const targetValid = target.validate();
    const parsedMax = Number(maxItems.trim());
    const maxValid = Number.isInteger(parsedMax) && parsedMax >= 1 && parsedMax <= 500;
    maxItemsError = maxValid ? '' : 'Max items must be an integer between 1 and 500.';
    if (!targetValid || !maxValid) {
      await focusFormError(form);
      return;
    }
    saving = true;
    try {
      const targetDatasetId = target.selectedDatasetId || (await target.create());
      if (!targetDatasetId) return;
      const result = await importEvalDatasetItemsFromLogs(
        targetDatasetId,
        { max_items: parsedMax, filters: activeLogFilters },
        crypto.randomUUID()
      );
      if (result.created_count === 0) {
        const projectName = target.projectNameFor(targetDatasetId);
        const scopeNote = projectName
          ? `Only matching requests in project ${projectName} are included.`
          : 'Only matching requests in the selected dataset project are included.';
        const skippedNote =
          result.skipped_count > 0
            ? `${result.skipped_count} request${result.skipped_count === 1 ? '' : 's'} skipped because payloads were missing or invalid`
            : '0 requests skipped';
        zeroSaveWarning = `Saved 0 requests to the selected dataset (${skippedNote}). ${scopeNote} Choose another target dataset or adjust the request filters.`;
        return;
      }
      saved = true;
      saving = false;
      const skippedNote =
        result.skipped_count > 0 ? ` (${result.skipped_count} skipped because payloads were missing or invalid)` : '';
      notify(`Saved ${result.created_count} request${result.created_count === 1 ? '' : 's'} to dataset${skippedNote}.`);
      onSaved?.(result);
      await tick();
      close();
    } catch (cause) {
      error = errorMessage(cause, 'Failed to save matching requests to dataset.');
    } finally {
      saving = false;
    }
  }
</script>

<FormDialog
  title="Save matching requests to dataset"
  description="Only matching requests in the dataset project are included. Dataset readers can see saved cases after the captured payloads expire."
  requiredLegend
  busy={saving}
  dirty={isDirty}
  {onClose}
>
  {#snippet children(close)}
    <form
      class="stack"
      novalidate
      onsubmit={(event) => void handleSubmit(event, close)}
      data-testid="save-logs-to-dataset-dialog"
    >
      <section class="filter-summary" aria-label="Active request filters">
        <span class="filter-summary-label">Active filters</span>
        {#if activeFilterChips.length > 0}
          <ul class="filter-chips">
            {#each activeFilterChips as chip (chip.key)}
              <li><StatusBadge label={chip.label} /></li>
            {/each}
          </ul>
        {:else}
          <p class="muted filter-summary-empty">
            No filters active — all requests in the dataset project are in scope.
          </p>
        {/if}
      </section>

      {#if target.loadError}
        <Callout tone="danger">
          {target.loadError}
          {#snippet actions()}
            <Button small variant="secondary" srContext="loading evaluation datasets" onclick={() => target.reload()}>
              Retry
            </Button>
          {/snippet}
        </Callout>
      {/if}
      {#if zeroSaveWarning}
        <Callout tone="warning" live="polite">{zeroSaveWarning}</Callout>
      {/if}
      {#if error}
        <Callout tone="danger">{error}</Callout>
      {/if}

      {#if target.loading}
        <Skeleton label="Loading evaluation datasets…" rows={2} />
      {:else}
        <DatasetTargetFields {target} />

        <InputField
          label="Max items (1–500)"
          required
          error={maxItemsError}
          inputmode="numeric"
          bind:value={maxItems}
          oninput={() => (maxItemsError = '')}
        />

        <div class="page-actions">
          <Button type="submit" variant="primary" busy={saving} disabled={!canSubmit}>Save to dataset</Button>
          <Button variant="quiet" disabled={saving} onclick={close}>Cancel</Button>
        </div>
      {/if}
    </form>
  {/snippet}
</FormDialog>

<style>
  .filter-summary {
    display: grid;
    gap: 0.375rem;
    padding: 0.625rem 0.75rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
    background: var(--surface-subtle);
  }

  .filter-summary-label {
    font-size: var(--text-caption);
    font-weight: 600;
    color: var(--foreground-muted);
  }

  .filter-chips {
    display: flex;
    flex-wrap: wrap;
    gap: 0.375rem;
    list-style: none;
    margin: 0;
    padding: 0;
  }

  .filter-summary-empty {
    margin: 0;
    font-size: var(--text-body-sm);
  }
</style>
