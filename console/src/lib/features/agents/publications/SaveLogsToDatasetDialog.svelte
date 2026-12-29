<script lang="ts">
  import { tick } from 'svelte';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { listProjects, type Project } from '#lib/domain/projects/api.js';
  import type { RequestFilters } from '#lib/domain/requests/api.js';
  import { errorMessage } from '#lib/management/http.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    createEvalDataset,
    importEvalDatasetItemsFromLogs,
    listEvalDatasets,
    type EvalDataset,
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

  const role = useRole();
  const canCreateDataset = $derived(role.allows('POST /api/v1/evals/datasets'));

  let datasets = $state<EvalDataset[]>([]);
  let projects = $state<Project[]>([]);
  let loadingLists = $state(true);
  let selectedDatasetId = $state('');
  let selectedProjectId = $state('');
  let newDatasetName = $state('');
  let maxItems = $state('50');
  let saving = $state(false);
  let saved = $state(false);
  let error = $state('');

  $effect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    loadingLists = true;
    error = '';
    const load = async () => {
      try {
        const [datasetRes, projectList] = await Promise.all([
          listEvalDatasets(filters.project_id || undefined, signal),
          !filters.project_id && canCreateDataset ? listProjects(signal).catch(() => []) : Promise.resolve([])
        ]);
        if (signal.aborted) return;
        datasets = datasetRes.items;
        projects = projectList;
        if (datasets.length > 0 && !selectedDatasetId) {
          selectedDatasetId = datasets[0].id;
        }
        if (filters.project_id) {
          selectedProjectId = filters.project_id;
        } else if (!selectedProjectId && projectList.length > 0) {
          selectedProjectId = projectList[0].id;
        }
      } catch (cause) {
        if (!signal.aborted) {
          error = errorMessage(cause, 'Failed to load evaluation datasets.');
        }
      } finally {
        if (!signal.aborted) {
          loadingLists = false;
        }
      }
    };
    void load();
    return () => {
      controller.abort();
    };
  });

  const datasetOptions = $derived(
    datasets.map((ds) => {
      const project = projects.find((item) => item.id === ds.project_id);
      return { value: ds.id, label: `${project ? project.name + ' / ' : ''}${ds.name} (${ds.item_count} items)` };
    })
  );
  const projectOptions = $derived(projects.map((proj) => ({ value: proj.id, label: proj.name })));
  const isDirty = $derived(!saved && (Boolean(newDatasetName.trim()) || maxItems !== '50'));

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

  async function handleSubmit(event: SubmitEvent, close: () => void) {
    event.preventDefault();
    if (saving) return;
    const parsedMax = Number(maxItems.trim());
    if (!Number.isInteger(parsedMax) || parsedMax < 1 || parsedMax > 500) {
      error = 'Max items must be an integer between 1 and 500.';
      return;
    }
    saving = true;
    error = '';
    try {
      let targetDatasetId = selectedDatasetId;
      if (!targetDatasetId && newDatasetName.trim()) {
        const owningProjectId = filters.project_id || selectedProjectId;
        if (!owningProjectId) {
          error = 'Choose a project before creating a new dataset.';
          return;
        }
        const created = await createEvalDataset(
          { project_id: owningProjectId, name: newDatasetName.trim() },
          crypto.randomUUID()
        );
        datasets = [created, ...datasets];
        targetDatasetId = created.id;
        selectedDatasetId = created.id;
        newDatasetName = '';
      }
      if (!targetDatasetId) {
        error = 'Choose an existing dataset or enter a new dataset name.';
        return;
      }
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
  busy={saving}
  dirty={isDirty}
  {onClose}
>
  {#snippet children(close)}
    <form class="stack" onsubmit={(event) => void handleSubmit(event, close)} data-testid="save-logs-to-dataset-dialog">
      {#if error}
        <Callout tone="danger">{error}</Callout>
      {/if}

      {#if loadingLists}
        <Skeleton label="Loading evaluation datasets…" rows={2} />
      {:else}
        <SelectField
          label="Target dataset"
          placeholder={canCreateDataset ? 'Create new dataset…' : 'Choose a dataset…'}
          options={datasetOptions}
          bind:value={selectedDatasetId}
        />

        {#if !selectedDatasetId && canCreateDataset}
          {#if !filters.project_id && projectOptions.length > 0}
            <SelectField
              label="Project"
              placeholder="Choose a project…"
              options={projectOptions}
              bind:value={selectedProjectId}
            />
          {/if}
          <InputField label="New dataset name" bind:value={newDatasetName} />
        {/if}

        <InputField label="Max items (1–500)" inputmode="numeric" bind:value={maxItems} />

        <div class="page-actions">
          <Button type="submit" variant="primary" busy={saving} disabled={saving}>Save to dataset</Button>
          <Button variant="quiet" disabled={saving} onclick={close}>Cancel</Button>
        </div>
      {/if}
    </form>
  {/snippet}
</FormDialog>
