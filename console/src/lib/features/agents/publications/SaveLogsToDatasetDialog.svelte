<script lang="ts">
  import { tick } from 'svelte';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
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

  const target = new DatasetTarget(
    'logs',
    () => filters.project_id,
    (message) => (error = message)
  );
  const isDirty = $derived(!saved && (Boolean(target.newDatasetName.trim()) || maxItems !== '50'));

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

  async function handleSubmit(event: SubmitEvent & { currentTarget: HTMLFormElement }, close: () => void) {
    event.preventDefault();
    if (saving) return;
    const form = event.currentTarget;
    error = '';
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
        { max_items: parsedMax, filters: toLogFilters(filters) },
        crypto.randomUUID()
      );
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
          <Button type="submit" variant="primary" busy={saving} disabled={saving}>Save to dataset</Button>
          <Button variant="quiet" disabled={saving} onclick={close}>Cancel</Button>
        </div>
      {/if}
    </form>
  {/snippet}
</FormDialog>
