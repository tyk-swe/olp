<script lang="ts">
  import { tick } from 'svelte';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import ConfirmDialog from '#lib/components/ConfirmDialog.svelte';
  import FilterStatus from '#lib/components/FilterStatus.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import TruncatedValue from '#lib/components/TruncatedValue.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { focusAfterRemoval, handoffFocusOnUnmount } from '#lib/a11y/focusHandoff.js';
  import { useExportController } from '#lib/editing/exportController.svelte.js';
  import { routeQueries, selectActiveRoutes } from '#lib/domain/routes/api.js';
  import { parseJsonObject } from '#lib/editing/json.js';
  import { formatDate } from '#lib/format.js';
  import { jobPollInterval } from '#lib/listing/jobPolling.svelte.js';
  import { errorMessage } from '#lib/management/http.js';
  import BulkImportDatasetDialog from './BulkImportDatasetDialog.svelte';
  import {
    cancelEvalRun,
    createEvalDataset,
    createEvalDatasetItem,
    createEvalRun,
    deleteEvalDatasetItem,
    EVAL_RUN_POLL_INTERVAL_MS,
    evalKeys,
    evalQueries,
    exportEvalDatasetJsonl,
    exportEvalRunCsv,
    exportEvalRunJsonl,
    isEvalRunActive,
    type EvalDataset,
    type EvalDatasetBulkImportResponse,
    type EvalDatasetItem,
    type EvalGraderConfig,
    type EvalRun,
    type EvalRunDetail,
    type EvalRunDiffGrader,
    type EvalRunDiffItem,
    type EvalRunDiffStatus
  } from './evalApi.js';
  import type { Publication, RevisionSummary } from './publicationApi.js';
  import { formatRevisionLabel } from './revisionFormat.js';

  type GraderDraft = EvalGraderConfig & { schemaText?: string };
  type PendingDeleteItem = { item: EvalDatasetItem; index: number; origin: HTMLButtonElement };

  const ITEMS_PER_PAGE = 25;

  let {
    publication,
    revisions,
    canManage
  }: { publication: Publication; revisions: readonly RevisionSummary[]; canManage: boolean } = $props();

  const queryClient = useQueryClient();

  let selectedDatasetId = $state('');
  let inspectedRunId = $state('');
  let compareRunId = $state('');
  let diffFilter = $state<EvalRunDiffStatus>('all');
  let pollingPaused = $state(false);
  let pollingAnnouncement = $state('');
  const panelId = $props.id();
  const newDatasetFormId = `${panelId}-new-dataset`;
  const newItemFormId = `${panelId}-new-item`;
  const diffFilterGroupName = `${panelId}-diff-filter`;
  let panel = $state<HTMLDivElement>();
  let runsSection = $state<HTMLDivElement | null>(null);
  let itemsContainer = $state<HTMLDivElement | null>(null);
  let gradersContainer = $state<HTMLDivElement | null>(null);

  let busyAction = $state('');
  let error = $state('');

  const routes = createQuery(() => ({ ...routeQueries.all(), select: selectActiveRoutes }));
  const datasetsQuery = createQuery(() => evalQueries.datasets(publication.project_id));
  const runsQuery = createQuery(() => {
    const isPaused = pollingPaused;
    return {
      ...evalQueries.runs(publication.id),
      refetchInterval: isPaused
        ? false
        : (query) =>
            jobPollInterval(
              query.state.data?.items.some((run) => isEvalRunActive(run.status)) ?? false,
              isPaused,
              EVAL_RUN_POLL_INTERVAL_MS
            ),
      refetchIntervalInBackground: false
    };
  });

  const datasetItemsQuery = createQuery(() => ({
    ...evalQueries.datasetItems(selectedDatasetId),
    enabled: Boolean(selectedDatasetId)
  }));
  const inspectedRunQuery = createQuery(() => {
    const isPaused = pollingPaused;
    return {
      ...evalQueries.run(inspectedRunId),
      enabled: Boolean(inspectedRunId),
      refetchInterval: isPaused
        ? false
        : (query) =>
            jobPollInterval(
              query.state.data != null && isEvalRunActive(query.state.data.status),
              isPaused,
              EVAL_RUN_POLL_INTERVAL_MS
            ),
      refetchIntervalInBackground: false
    };
  });
  const diffEnabled = $derived(Boolean(inspectedRunId && compareRunId && inspectedRunId !== compareRunId));
  const runDiffQuery = createQuery(() => {
    const isPaused = pollingPaused;
    return {
      ...evalQueries.runDiff(inspectedRunId, compareRunId),
      enabled: diffEnabled,
      refetchInterval: isPaused
        ? false
        : (query) =>
            jobPollInterval(
              query.state.data != null &&
                (isEvalRunActive(query.state.data.baseline.status) ||
                  isEvalRunActive(query.state.data.candidate.status)),
              isPaused,
              EVAL_RUN_POLL_INTERVAL_MS
            ),
      refetchIntervalInBackground: false
    };
  });

  // New dataset form
  let showNewDataset = $state(false);
  let newDatasetName = $state('');
  let newDatasetDesc = $state('');

  // New item form & test case browsing
  let showNewItem = $state(false);
  let showImportDialog = $state(false);
  let newItemInput = $state('');
  let newItemVariables = $state('{}');
  let newItemExpected = $state('');
  let itemFilterQuery = $state('');
  let itemPage = $state(0);
  let pendingDelete = $state<PendingDeleteItem | null>(null);
  let pendingDeleteConfirmed = false;

  // Run launcher config
  let primaryRevisionId = $state('');
  let compareRevisionId = $state('');
  let routeSlug = $state('');
  let maxItems = $state('50');
  let maxCostUsd = $state('1.00');
  let graders = $state<GraderDraft[]>([
    { name: 'expected_match', type: 'substring', case_sensitive: false, trim_whitespace: true }
  ]);

  const datasets = $derived(datasetsQuery.data?.items ?? []);
  const selectedDataset = $derived(datasets.find((ds) => ds.id === selectedDatasetId) ?? null);
  const datasetItems = $derived(selectedDatasetId ? (datasetItemsQuery.data?.items ?? []) : []);
  const normalizedItemFilter = $derived(itemFilterQuery.trim().toLowerCase());
  const filteredDatasetItems = $derived(
    normalizedItemFilter
      ? datasetItems.filter(
          (item) =>
            (item.input ?? '').toLowerCase().includes(normalizedItemFilter) ||
            (item.expected_output ?? '').toLowerCase().includes(normalizedItemFilter)
        )
      : datasetItems
  );
  const totalItemPages = $derived(Math.max(1, Math.ceil(filteredDatasetItems.length / ITEMS_PER_PAGE)));
  const safeItemPage = $derived(Math.min(itemPage, totalItemPages - 1));
  const pageStart = $derived(safeItemPage * ITEMS_PER_PAGE);
  const pagedDatasetItems = $derived(filteredDatasetItems.slice(pageStart, pageStart + ITEMS_PER_PAGE));
  const runs = $derived(runsQuery.data?.items ?? []);
  const inspectedRun = $derived(inspectedRunId ? (inspectedRunQuery.data ?? null) : null);
  const singleCompareRun = $derived(
    !diffEnabled && compareRunId ? (runs.find((run) => run.id === compareRunId) ?? null) : null
  );
  const runDiff = $derived(diffEnabled && runDiffQuery.data?.summary ? runDiffQuery.data : null);
  const hasActiveRuns = $derived(runs.some((run) => isEvalRunActive(run.status)));
  const inspectedRunActive = $derived(inspectedRun != null && isEvalRunActive(inspectedRun.status));
  const diffRunActive = $derived(
    runDiff != null && (isEvalRunActive(runDiff.baseline.status) || isEvalRunActive(runDiff.candidate.status))
  );
  const pollingActive = $derived(hasActiveRuns || inspectedRunActive || diffRunActive);
  const runsRefreshing = $derived(
    runsQuery.isFetching ||
      (Boolean(inspectedRunId) && inspectedRunQuery.isFetching) ||
      (diffEnabled && runDiffQuery.isFetching)
  );
  const filteredDiffItems = $derived.by(() => {
    const items = runDiff?.items ?? [];
    if (diffFilter === 'all') return items;
    if (diffFilter === 'changed') return items.filter((item) => item.classification !== 'unchanged');
    return items.filter((item) => item.classification === diffFilter);
  });
  const diffFilterOptions = $derived.by(() => {
    const summary = runDiff?.summary;
    return [
      { value: 'all', label: `All (${summary?.total_items ?? 0})` },
      { value: 'changed', label: `Changed (${summary?.changed ?? 0})` },
      { value: 'regressed', label: `Regressions (${summary?.regressed ?? 0})` },
      { value: 'improved', label: `Improvements (${summary?.improved ?? 0})` },
      { value: 'unchanged', label: `Unchanged (${summary?.unchanged ?? 0})` }
    ];
  });
  const refreshing = $derived(
    datasetsQuery.isFetching ||
      runsQuery.isFetching ||
      routes.isFetching ||
      (Boolean(selectedDatasetId) && datasetItemsQuery.isFetching)
  );

  const datasetOptions = $derived(
    datasets.map((ds) => ({ value: ds.id, label: `${ds.name} (${ds.item_count} items)` }))
  );
  const datasetNameById = $derived(new Map(datasets.map((ds) => [ds.id, ds.name])));
  const revisionOptions = $derived(revisions.map((rev) => ({ value: rev.id, label: formatRevisionLabel(rev) })));
  const routeOptions = $derived(
    (routes.data ?? [])
      .filter((route) => route.project_id === publication.project_id)
      .map((route) => ({ value: route.slug, label: route.slug }))
  );
  const graderTypeOptions = [
    { value: 'exact_match' as EvalGraderConfig['type'], label: 'Exact match' },
    { value: 'substring' as EvalGraderConfig['type'], label: 'Substring' },
    { value: 'regex' as EvalGraderConfig['type'], label: 'Regex' },
    { value: 'json_schema' as EvalGraderConfig['type'], label: 'JSON Schema' },
    { value: 'llm_rubric' as EvalGraderConfig['type'], label: 'LLM Rubric' }
  ];

  $effect(() => {
    if (datasets.length > 0 && !datasets.some((dataset) => dataset.id === selectedDatasetId)) {
      selectedDatasetId = datasets[0].id;
    } else if (datasetsQuery.isSuccess && datasets.length === 0) {
      selectedDatasetId = '';
    }
  });

  $effect(() => {
    if (!revisions.some((rev) => rev.id === primaryRevisionId)) {
      primaryRevisionId = revisions[0]?.id ?? '';
    }
    if (compareRevisionId && !revisions.some((rev) => rev.id === compareRevisionId)) {
      compareRevisionId = '';
    }
  });

  $effect(() => {
    if (!routeOptions.some((option) => option.value === routeSlug)) {
      routeSlug = routeOptions[0]?.value ?? '';
    }
  });

  let previousPollingActive: boolean | undefined;
  $effect.pre(() => {
    const isActive = pollingActive;
    if (previousPollingActive && !isActive && runsSection) {
      const pauseButton = runsSection.querySelector<HTMLButtonElement>('[data-runs-polling-toggle]');
      const refreshButton = runsSection.querySelector<HTMLButtonElement>('[data-runs-refresh]');
      if (pauseButton && document.activeElement === pauseButton && refreshButton && !refreshButton.disabled) {
        refreshButton.focus();
      }
    }
    previousPollingActive = isActive;
  });

  async function refreshAll() {
    error = '';
    await Promise.all([
      datasetsQuery.refetch(),
      runsQuery.refetch(),
      routes.refetch(),
      ...(selectedDatasetId ? [datasetItemsQuery.refetch()] : []),
      ...(inspectedRunId ? [inspectedRunQuery.refetch()] : []),
      ...(diffEnabled ? [runDiffQuery.refetch()] : [])
    ]);
  }

  async function refreshRuns() {
    error = '';
    await Promise.all([
      runsQuery.refetch(),
      ...(inspectedRunId ? [inspectedRunQuery.refetch()] : []),
      ...(diffEnabled ? [runDiffQuery.refetch()] : [])
    ]);
  }

  function togglePolling() {
    pollingPaused = !pollingPaused;
    pollingAnnouncement = pollingPaused ? 'Auto-refresh paused.' : 'Auto-refresh resumed.';
  }

  async function handleCreateDataset() {
    if (!newDatasetName.trim() || busyAction) return;
    busyAction = 'create-dataset';
    error = '';
    try {
      const created = await createEvalDataset(
        { project_id: publication.project_id, name: newDatasetName.trim(), description: newDatasetDesc.trim() },
        crypto.randomUUID()
      );
      queryClient.setQueryData<{ items: EvalDataset[] }>(evalKeys.datasets(publication.project_id), (prev) => ({
        items: [created, ...(prev?.items ?? [])]
      }));
      selectedDatasetId = created.id;
      newDatasetName = '';
      newDatasetDesc = '';
      showNewDataset = false;
      notify(`Created dataset "${created.name}".`);
    } catch (cause) {
      error = errorMessage(cause, 'Failed to create dataset.');
    } finally {
      busyAction = '';
    }
  }

  async function handleAddItem() {
    const datasetId = selectedDatasetId;
    if (!datasetId || busyAction) return;
    const parsedVars = parseJsonObject(newItemVariables.trim() || '{}');
    if (!parsedVars) {
      error = 'Variables must be a JSON object.';
      return;
    }
    busyAction = 'add-item';
    error = '';
    try {
      const created = await createEvalDatasetItem(
        datasetId,
        { input: newItemInput, variables: parsedVars, expected_output: newItemExpected },
        crypto.randomUUID()
      );
      queryClient.setQueryData<{ items: EvalDatasetItem[] }>(evalKeys.datasetItems(datasetId), (prev) => ({
        items: [...(prev?.items ?? []), created]
      }));
      queryClient.setQueryData<{ items: EvalDataset[] }>(evalKeys.datasets(publication.project_id), (prev) =>
        prev
          ? { items: prev.items.map((ds) => (ds.id === datasetId ? { ...ds, item_count: ds.item_count + 1 } : ds)) }
          : prev
      );
      newItemInput = '';
      newItemVariables = '{}';
      newItemExpected = '';
      showNewItem = false;
      notify('Added test case to dataset.');
    } catch (cause) {
      error = errorMessage(cause, 'Failed to add dataset item.');
    } finally {
      busyAction = '';
    }
  }

  const datasetExport = useExportController({
    jsonl: { label: 'Dataset JSONL', fallback: 'Failed to export dataset as JSONL.' }
  });
  const runExport = useExportController({
    csv: { label: 'Run CSV', fallback: 'Failed to export evaluation run as CSV.' },
    jsonl: { label: 'Run JSONL', fallback: 'Failed to export evaluation run as JSONL.' }
  });
  $effect(() => {
    void publication.project_id;
    void selectedDatasetId;
    datasetExport.reset();
    itemFilterQuery = '';
    itemPage = 0;
  });

  $effect(() => {
    void publication.project_id;
    void inspectedRunId;
    runExport.reset();
  });

  $effect(() => {
    void inspectedRunId;
    void compareRunId;
    diffFilter = 'all';
  });

  $effect(() => {
    void normalizedItemFilter;
    itemPage = 0;
  });

  $effect(() => {
    if (itemPage >= totalItemPages) {
      itemPage = Math.max(0, totalItemPages - 1);
    }
  });

  function handleExportDatasetJsonl() {
    const datasetId = selectedDatasetId;
    if (!datasetId || busyAction) return;
    const slug = datasetNameById
      .get(datasetId)
      ?.toLowerCase()
      .replace(/[^a-z0-9]+/g, '-')
      .replace(/^-+|-+$/g, '');
    void datasetExport.run('jsonl', {
      fetch: (signal) => exportEvalDatasetJsonl(datasetId, signal),
      filename: `dataset-${slug || datasetId.slice(0, 8)}.jsonl`,
      type: 'application/x-ndjson'
    });
  }

  function handleExportRun(format: 'csv' | 'jsonl') {
    const runId = inspectedRunId;
    if (!runId) return;
    if (format === 'csv') {
      void runExport.run('csv', {
        fetch: (signal) => exportEvalRunCsv(runId, signal),
        filename: `eval-run-${runId}.csv`,
        type: 'text/csv; charset=utf-8'
      });
      return;
    }
    void runExport.run('jsonl', {
      fetch: (signal) => exportEvalRunJsonl(runId, signal),
      filename: `eval-run-${runId}.jsonl`,
      type: 'application/x-ndjson; charset=utf-8'
    });
  }

  function handleBulkImported(result: EvalDatasetBulkImportResponse) {
    const datasetId = selectedDatasetId;
    if (!datasetId) return;
    queryClient.setQueryData<{ items: EvalDatasetItem[] }>(evalKeys.datasetItems(datasetId), (prev) => ({
      items: [...(prev?.items ?? []), ...result.items]
    }));
    queryClient.setQueryData<{ items: EvalDataset[] }>(evalKeys.datasets(publication.project_id), (prev) =>
      prev
        ? { items: prev.items.map((ds) => (ds.id === datasetId ? { ...ds, item_count: result.item_count } : ds)) }
        : prev
    );
  }

  function formatDeletePreview(input: string): string {
    const collapsed = input.replace(/\s+/g, ' ').trim();
    if (collapsed.length <= 120) return collapsed;
    return `${collapsed.slice(0, 119)}…`;
  }

  function requestDeleteItem(item: EvalDatasetItem, idx: number, origin: HTMLButtonElement) {
    if (!selectedDatasetId || busyAction) return;
    pendingDeleteConfirmed = false;
    pendingDelete = { item, index: idx, origin };
  }

  async function handleDeleteDialogClose() {
    const target = pendingDelete;
    const confirmed = pendingDeleteConfirmed;
    pendingDelete = null;
    pendingDeleteConfirmed = false;
    if (!confirmed || !target) return;
    await tick();
    await handleDeleteItem(target.item.id, target.index, target.origin);
  }

  async function handleDeleteItem(itemId: string, idx: number, origin: HTMLButtonElement) {
    const datasetId = selectedDatasetId;
    if (!datasetId || busyAction) return;
    busyAction = `delete-item:${itemId}`;
    error = '';
    try {
      await deleteEvalDatasetItem(datasetId, itemId, crypto.randomUUID());
      queryClient.setQueryData<{ items: EvalDatasetItem[] }>(evalKeys.datasetItems(datasetId), (prev) =>
        prev ? { items: prev.items.filter((item) => item.id !== itemId) } : prev
      );
      queryClient.setQueryData<{ items: EvalDataset[] }>(evalKeys.datasets(publication.project_id), (prev) =>
        prev
          ? {
              items: prev.items.map((ds) =>
                ds.id === datasetId ? { ...ds, item_count: Math.max(0, ds.item_count - 1) } : ds
              )
            }
          : prev
      );
      void focusAfterRemoval({
        index: idx,
        origin,
        container: panel,
        fallback: ['[data-add-item]', '[data-eval-refresh]'],
        getItems: () => itemsContainer?.querySelectorAll<HTMLElement>('[data-item-delete]') ?? null
      });
    } catch (cause) {
      error = errorMessage(cause, 'Failed to delete dataset item.');
    } finally {
      busyAction = '';
    }
  }

  function addGrader() {
    graders = [...graders, { name: `grader_${graders.length + 1}`, type: 'exact_match' }];
  }

  function removeGrader(index: number, origin: HTMLButtonElement) {
    graders = graders.filter((_, i) => i !== index);
    void focusAfterRemoval({
      index,
      container: gradersContainer,
      origin,
      fallback: '[data-add-grader]',
      getItems: () => gradersContainer?.querySelectorAll<HTMLElement>('[data-grader-remove]') ?? null
    });
  }

  function resetGraderFields(index: number) {
    const current = graders[index];
    if (!current) return;
    const next: GraderDraft = { name: current.name, type: current.type };
    if (current.type === 'exact_match' || current.type === 'substring') {
      next.case_sensitive = false;
      next.trim_whitespace = true;
    }
    graders[index] = next;
  }

  function serializeGrader(grader: GraderDraft): { config: EvalGraderConfig } | { error: string } {
    switch (grader.type) {
      case 'exact_match':
        return {
          config: {
            name: grader.name,
            type: 'exact_match',
            ...(grader.case_sensitive !== undefined ? { case_sensitive: grader.case_sensitive } : {}),
            ...(grader.trim_whitespace !== undefined ? { trim_whitespace: grader.trim_whitespace } : {})
          }
        };
      case 'substring':
        return {
          config: {
            name: grader.name,
            type: 'substring',
            ...(grader.value ? { value: grader.value } : {}),
            ...(grader.case_sensitive !== undefined ? { case_sensitive: grader.case_sensitive } : {}),
            ...(grader.trim_whitespace !== undefined ? { trim_whitespace: grader.trim_whitespace } : {})
          }
        };
      case 'regex':
        return {
          config: {
            name: grader.name,
            type: 'regex',
            ...(grader.pattern ? { pattern: grader.pattern } : {}),
            ...(grader.case_sensitive !== undefined ? { case_sensitive: grader.case_sensitive } : {})
          }
        };
      case 'json_schema': {
        const schema = parseJsonObject(grader.schemaText ?? '');
        if (!schema) {
          return { error: 'Enter a JSON schema object for ' + grader.name + '.' };
        }
        return { config: { name: grader.name, type: 'json_schema', schema } };
      }
      case 'llm_rubric':
        return {
          config: {
            name: grader.name,
            type: 'llm_rubric',
            ...(grader.rubric ? { rubric: grader.rubric } : {}),
            ...(grader.judge_route ? { judge_route: grader.judge_route } : {})
          }
        };
    }
  }

  async function handleLaunchRun() {
    if (!selectedDatasetId || !primaryRevisionId || !routeSlug || busyAction) return;
    const parsedMaxItems = Number(maxItems);
    const parsedMaxCost = maxCostUsd.trim() ? Number(maxCostUsd) : undefined;
    if (!Number.isInteger(parsedMaxItems) || parsedMaxItems < 1 || parsedMaxItems > 500) {
      error = 'Max items must be an integer between 1 and 500.';
      return;
    }
    if (parsedMaxCost !== undefined && (!Number.isFinite(parsedMaxCost) || parsedMaxCost <= 0)) {
      error = 'Max cost must be a positive number.';
      return;
    }
    const configs: EvalGraderConfig[] = [];
    for (const grader of graders) {
      const result = serializeGrader(grader);
      if ('error' in result) {
        error = result.error;
        return;
      }
      configs.push(result.config);
    }
    busyAction = 'launch-run';
    error = '';
    try {
      const targets = [primaryRevisionId];
      if (compareRevisionId && compareRevisionId !== primaryRevisionId) {
        targets.push(compareRevisionId);
      }
      const createdRuns: EvalRun[] = [];
      let failedRevisionId = '';
      let launchCause: unknown = null;
      for (const revId of targets) {
        try {
          const run = await createEvalRun(
            {
              dataset_id: selectedDatasetId,
              prompt_id: publication.id,
              revision_id: revId,
              route_slug: routeSlug,
              graders: configs,
              max_items: parsedMaxItems,
              max_cost_usd: parsedMaxCost
            },
            crypto.randomUUID()
          );
          createdRuns.push(run);
          queryClient.setQueryData<{ items: EvalRun[] }>(evalKeys.runs(publication.id), (prev) => ({
            items: [run, ...(prev?.items ?? [])]
          }));
        } catch (cause) {
          failedRevisionId = revId;
          launchCause = cause;
          break;
        }
      }
      if (createdRuns.length > 0) {
        pollingPaused = false;
        inspectedRunId = createdRuns[0].id;
        compareRunId = createdRuns[1]?.id ?? '';
      }
      if (launchCause) {
        const detail = errorMessage(launchCause, 'Failed to start evaluation run.');
        if (createdRuns.length > 0) {
          const first = createdRuns[0];
          error = `Started run ${first.id.slice(0, 8)} for revision ${first.revision_id.slice(0, 8)}, but failed to start comparison run for revision ${failedRevisionId.slice(0, 8)}: ${detail}`;
        } else {
          error = detail;
        }
      } else {
        notify(
          createdRuns.length > 1
            ? `Started ${createdRuns.length} comparison evaluation runs.`
            : 'Started evaluation run.'
        );
      }
    } finally {
      busyAction = '';
    }
  }

  function refetchDiff() {
    if (diffEnabled) void runDiffQuery.refetch();
  }

  function inspectRun(runId: string, asCompare: boolean) {
    if (asCompare) {
      if (compareRunId === runId) {
        compareRunId = '';
        return;
      }
      if (inspectedRunId === runId) {
        return;
      }
      if (!inspectedRunId && compareRunId) {
        inspectedRunId = compareRunId;
        compareRunId = runId;
        return;
      }
      compareRunId = runId;
      return;
    }
    if (inspectedRunId === runId) {
      inspectedRunId = '';
      return;
    }
    if (compareRunId === runId) {
      compareRunId = '';
    }
    inspectedRunId = runId;
  }

  function clearComparison() {
    compareRunId = '';
  }

  function closeRunDetail() {
    inspectedRunId = '';
  }

  function activeRunProgressText(run: EvalRunDetail): string {
    if (run.status === 'queued') {
      return pollingPaused
        ? 'Evaluation is queued — auto-refresh is paused. Resume or click Refresh run to check for updates.'
        : 'Evaluation is queued — waiting to start. Results update automatically.';
    }
    const completed = run.completed_items ?? run.results.length;
    const progress =
      run.total_items > 0
        ? `${completed} of ${run.total_items} items completed.`
        : `${run.results.length} item${run.results.length === 1 ? '' : 's'} completed.`;
    return pollingPaused
      ? `Evaluation is running — ${progress} Auto-refresh is paused.`
      : `Evaluation is running — ${progress} Results update automatically.`;
  }

  async function handleCancelRun(runId: string) {
    if (busyAction) return;
    busyAction = `cancel:${runId}`;
    error = '';
    try {
      const updated = await cancelEvalRun(runId, crypto.randomUUID());
      queryClient.setQueryData<{ items: EvalRun[] }>(evalKeys.runs(publication.id), (prev) =>
        prev ? { items: prev.items.map((r) => (r.id === updated.id ? updated : r)) } : prev
      );
      queryClient.setQueryData<EvalRunDetail>(evalKeys.run(updated.id), (prev) =>
        prev ? { ...prev, ...updated } : prev
      );
      refetchDiff();
      notify('Evaluation run cancelled.');
    } catch (cause) {
      error = errorMessage(cause, 'Failed to cancel run.');
    } finally {
      busyAction = '';
    }
  }

  function statusTone(status: string): 'success' | 'warning' | 'danger' | '' {
    if (status === 'completed' || status === 'passed') return 'success';
    if (status === 'failed' || status === 'error') return 'danger';
    if (status === 'cancelled' || status === 'skipped') return 'warning';
    return '';
  }

  function diffClassTone(classification: EvalRunDiffItem['classification']): 'success' | 'warning' | 'danger' | '' {
    if (classification === 'improved') return 'success';
    if (classification === 'regressed') return 'danger';
    if (classification === 'unchanged') return '';
    return 'warning';
  }

  function diffClassLabel(classification: EvalRunDiffItem['classification']): string {
    switch (classification) {
      case 'regressed':
        return 'Regressed';
      case 'improved':
        return 'Improved';
      case 'changed':
        return 'Changed';
      case 'unchanged':
        return 'Unchanged';
      case 'baseline_only':
        return 'Baseline only';
      case 'candidate_only':
        return 'Candidate only';
    }
  }

  function formatPassRateDelta(delta: number | null | undefined): string {
    if (delta === null || delta === undefined) return '—';
    const pct = Math.round(delta * 100);
    return `${pct > 0 ? '+' : ''}${pct}%`;
  }

  function formatCostDelta(delta: number | null | undefined): string {
    if (delta === null || delta === undefined) return '—';
    const sign = delta > 0 ? '+' : delta < 0 ? '-' : '';
    return `${sign}$${Math.abs(delta).toFixed(4)}`;
  }

  function formatLatencyDelta(delta: number | null | undefined): string {
    if (delta === null || delta === undefined) return '—';
    const rounded = Math.round(delta);
    return `${rounded > 0 ? '+' : ''}${rounded} ms`;
  }

  function formatGraderDelta(grader: EvalRunDiffGrader): string {
    const basePart =
      grader.baseline_passed !== undefined && grader.baseline_passed !== null
        ? `${grader.baseline_passed ? 'pass' : 'fail'} (${(grader.baseline_score ?? 0).toFixed(2)})`
        : '—';
    const candPart =
      grader.candidate_passed !== undefined && grader.candidate_passed !== null
        ? `${grader.candidate_passed ? 'pass' : 'fail'} (${(grader.candidate_score ?? 0).toFixed(2)})`
        : '—';
    const deltaPart =
      grader.score_delta !== undefined && grader.score_delta !== null
        ? ` [${grader.score_delta > 0 ? '+' : ''}${grader.score_delta.toFixed(2)}]`
        : '';
    return `${grader.name}: ${basePart} → ${candPart}${deltaPart}`;
  }

  function graderDeltaTone(grader: EvalRunDiffGrader): 'success' | 'warning' | 'danger' | '' {
    if (grader.baseline_passed === true && grader.candidate_passed === false) return 'danger';
    if (grader.baseline_passed === false && grader.candidate_passed === true) return 'success';
    if (grader.score_delta !== undefined && grader.score_delta !== null) {
      if (grader.score_delta > 0) return 'success';
      if (grader.score_delta < 0) return 'danger';
    }
    if (
      grader.baseline_passed === undefined ||
      grader.baseline_passed === null ||
      grader.candidate_passed === undefined ||
      grader.candidate_passed === null
    ) {
      return 'warning';
    }
    return '';
  }

  function passRate(run: EvalRun): string {
    if (!run.total_items) return '—';
    return `${Math.round((run.passed_items / run.total_items) * 100)}% (${run.passed_items}/${run.total_items})`;
  }

  function datasetLabel(datasetId: string | undefined): string {
    if (!datasetId) return 'Dataset';
    return datasetNameById.get(datasetId) ?? `Dataset ${datasetId.slice(0, 8)}`;
  }

  function revisionLabel(revisionId: string): string {
    const idx = revisions.findIndex((rev) => rev.id === revisionId);
    if (idx === -1) return 'Revision';
    const rev = revisions[idx];
    const tags = [rev.current ? 'current' : '', ...rev.labels].filter(Boolean);
    if (tags.length > 0) return tags.join(', ');
    return idx === 0 ? 'Latest' : `Rev -${idx}`;
  }
</script>

<div class="stack eval-panel" data-testid="prompt-eval-panel" bind:this={panel}>
  <div class="eval-head">
    <h3>Evaluation runner</h3>
    <Button variant="quiet" data-eval-refresh busy={refreshing} disabled={refreshing} onclick={() => void refreshAll()}>
      Refresh
    </Button>
  </div>
  <p class="section-help">
    Run project evaluation datasets against any published prompt revision (or compare two revisions side-by-side) using
    deterministic and rubric graders within strict item and cost bounds.
  </p>

  {#if error}
    <div use:handoffFocusOnUnmount={{ target: '[data-eval-refresh]' }}>
      <Callout tone="danger">
        {error}
        {#snippet actions()}
          <Button small variant="quiet" onclick={() => (error = '')}>Dismiss</Button>
        {/snippet}
      </Callout>
    </div>
  {/if}

  <div class="eval-section stack">
    <div class="section-bar">
      <h4>1. Dataset &amp; test cases</h4>
      {#if canManage}
        <Button
          variant="quiet"
          data-new-dataset
          aria-expanded={showNewDataset}
          aria-controls={showNewDataset ? newDatasetFormId : undefined}
          onclick={() => (showNewDataset = !showNewDataset)}
        >
          {showNewDataset ? 'Cancel' : 'New dataset'}
        </Button>
      {/if}
    </div>

    {#if datasetsQuery.isError}
      <QueryError query={datasetsQuery} title="Could not load datasets" />
    {/if}

    {#if showNewDataset}
      <div class="subcard stack" id={newDatasetFormId} use:handoffFocusOnUnmount={{ target: '[data-new-dataset]' }}>
        <InputField label="Dataset name" required bind:value={newDatasetName} />
        <InputField label="Description" bind:value={newDatasetDesc} />
        <div class="page-actions">
          <Button
            variant="primary"
            disabled={!newDatasetName.trim() || !!busyAction}
            busy={busyAction === 'create-dataset'}
            onclick={() => void handleCreateDataset()}
          >
            Create dataset
          </Button>
        </div>
      </div>
    {/if}

    <div class="row-inline">
      <div class="grow">
        <SelectField
          inline
          label="Evaluation dataset"
          placeholder={datasetsQuery.isPending ? 'Loading datasets…' : 'Choose a dataset…'}
          disabled={datasetsQuery.isPending}
          options={datasetOptions}
          bind:value={selectedDatasetId}
        />
      </div>
      {#if selectedDatasetId && canManage}
        <Button
          variant="quiet"
          data-add-item
          aria-expanded={showNewItem}
          aria-controls={showNewItem ? newItemFormId : undefined}
          onclick={() => (showNewItem = !showNewItem)}
        >
          {showNewItem ? 'Close' : 'Add test case'}
        </Button>
        <Button variant="quiet" disabled={!!busyAction} onclick={() => (showImportDialog = true)}>Import items</Button>
      {/if}
      {#if selectedDatasetId}
        <Button
          variant="quiet"
          data-export-dataset
          busy={datasetExport.busy('jsonl')}
          disabled={!!busyAction}
          onclick={handleExportDatasetJsonl}
        >
          Export JSONL
        </Button>
      {/if}
    </div>

    {#if datasetExport.hasErrors}
      <div use:handoffFocusOnUnmount={{ target: '[data-export-dataset]' }}>
        <Callout tone="danger">
          {datasetExport.error('jsonl')}
          {#snippet actions()}<Button small variant="quiet" onclick={() => datasetExport.dismiss()}>
              Dismiss
            </Button>{/snippet}
        </Callout>
      </div>
    {/if}

    {#if showImportDialog && selectedDatasetId}
      <BulkImportDatasetDialog
        datasetId={selectedDatasetId}
        datasetName={datasetLabel(selectedDatasetId)}
        itemCount={selectedDataset?.item_count ?? 0}
        onImported={handleBulkImported}
        onClose={() => (showImportDialog = false)}
      />
    {/if}

    {#if showNewItem && selectedDatasetId}
      <div class="subcard stack" id={newItemFormId} use:handoffFocusOnUnmount={{ target: '[data-add-item]' }}>
        <TextareaField label="Input prompt / message" rows={2} bind:value={newItemInput} />
        <TextareaField label="Variables (JSON object)" rows={2} bind:value={newItemVariables} />
        <TextareaField label="Expected output" rows={2} bind:value={newItemExpected} />
        <div class="page-actions">
          <Button
            variant="primary"
            disabled={!!busyAction}
            busy={busyAction === 'add-item'}
            onclick={() => void handleAddItem()}
          >
            Save test case
          </Button>
        </div>
      </div>
    {/if}

    {#if selectedDatasetId && datasetItemsQuery.isError}
      <QueryError query={datasetItemsQuery} title="Could not load test cases" />
    {:else if selectedDatasetId && datasetItemsQuery.isPending}
      <Skeleton label="Loading test cases…" rows={1} />
    {:else if selectedDatasetId && datasetItems.length > 0}
      <details>
        <summary>{datasetItems.length} test case{datasetItems.length === 1 ? '' : 's'} in selected dataset</summary>
        <div class="items-toolbar">
          <div class="grow">
            <InputField
              inline
              full
              type="search"
              label="Filter test cases"
              placeholder="Filter by input or expected output…"
              bind:value={itemFilterQuery}
            />
          </div>
          <FilterStatus
            count={filteredDatasetItems.length}
            filtering={Boolean(normalizedItemFilter)}
            itemLabel={['test case', 'test cases']}
            paginated={totalItemPages > 1}
            emptyMessage={`No test cases match "${itemFilterQuery.trim()}".`}
            filterKey={normalizedItemFilter}
          />
        </div>
        {#if filteredDatasetItems.length === 0}
          <p class="section-help items-empty">No test cases match "{itemFilterQuery.trim()}".</p>
        {:else}
          <div class="items-list" bind:this={itemsContainer}>
            {#each pagedDatasetItems as item, idx (item.id)}
              <div class="item-row">
                <div class="item-body">
                  <div><strong>Input:</strong> {item.input || '—'}</div>
                  <div><strong>Vars:</strong> <code>{JSON.stringify(item.variables ?? {})}</code></div>
                  <div><strong>Expected:</strong> {item.expected_output || '—'}</div>
                </div>
                {#if canManage}
                  <Button
                    variant="quiet"
                    data-item-delete
                    srContext={`test case ${pageStart + idx + 1}`}
                    busy={busyAction === `delete-item:${item.id}`}
                    disabled={!!busyAction}
                    onclick={(event) => requestDeleteItem(item, idx, event.currentTarget)}
                  >
                    Delete
                  </Button>
                {/if}
              </div>
            {/each}
          </div>
          <nav class="items-pagination" aria-label="Test case pages">
            <span class="items-range" aria-live="polite" aria-atomic="true">
              Showing {pageStart + 1}–{pageStart + pagedDatasetItems.length} of {filteredDatasetItems.length}
              {#if normalizedItemFilter}
                (filtered from {datasetItems.length})
              {/if}
            </span>
            {#if totalItemPages > 1}
              <div class="items-pagination-actions">
                <Button
                  small
                  variant="quiet"
                  disabled={safeItemPage === 0}
                  onclick={() => (itemPage = Math.max(0, safeItemPage - 1))}
                >
                  Previous
                </Button>
                <span class="items-range">Page {safeItemPage + 1} of {totalItemPages}</span>
                <Button
                  small
                  variant="quiet"
                  disabled={safeItemPage >= totalItemPages - 1}
                  onclick={() => (itemPage = Math.min(totalItemPages - 1, safeItemPage + 1))}
                >
                  Next
                </Button>
              </div>
            {/if}
          </nav>
        {/if}
      </details>
    {/if}

    {#if pendingDelete}
      <ConfirmDialog
        title="Delete test case?"
        body={pendingDelete.item.input.trim()
          ? `Delete test case "${formatDeletePreview(pendingDelete.item.input)}"? This action cannot be undone.`
          : 'Delete this test case? This action cannot be undone.'}
        confirmLabel="Delete test case"
        danger={true}
        onSettle={(confirmed) => {
          pendingDeleteConfirmed = confirmed;
        }}
        onClose={() => void handleDeleteDialogClose()}
      />
    {/if}
  </div>

  <div class="eval-section stack">
    <h4>2. Launch run</h4>
    {#if routes.isError}
      <QueryError query={routes} title="Could not load routes" />
    {:else if routes.isPending}
      <Skeleton label="Loading active routes…" rows={1} />
    {/if}
    <div class="grid-2">
      <SelectField
        label="Target revision"
        placeholder="Select revision…"
        options={revisionOptions}
        bind:value={primaryRevisionId}
      />
      <SelectField
        label="Compare revision (optional)"
        placeholder="None (single run)"
        options={revisionOptions}
        bind:value={compareRevisionId}
      />
      <SelectField
        label="Route"
        placeholder={routes.isPending ? 'Loading routes…' : 'Select route…'}
        disabled={routes.isPending || routes.isError}
        options={routeOptions}
        bind:value={routeSlug}
      />
      <div class="row-inline">
        <InputField label="Max items" bind:value={maxItems} />
        <InputField label="Max cost (USD)" bind:value={maxCostUsd} />
      </div>
    </div>

    <div class="stack" bind:this={gradersContainer}>
      <div class="section-bar">
        <strong>Graders</strong>
        <Button variant="quiet" disabled={graders.length >= 16} data-add-grader onclick={addGrader}>Add grader</Button>
      </div>
      {#each graders as grader, idx (idx)}
        <div class="grader-row">
          <InputField inline label={`Grader ${idx + 1} name`} placeholder="Grader name" bind:value={grader.name} />
          <SelectField
            inline
            label={`Grader ${idx + 1} type`}
            options={graderTypeOptions}
            bind:value={grader.type}
            onchange={() => resetGraderFields(idx)}
          />
          {#if grader.type === 'substring'}
            <InputField
              inline
              label={`Grader ${idx + 1} substring`}
              placeholder="Substring (defaults to expected output)"
              bind:value={grader.value}
            />
          {:else if grader.type === 'regex'}
            <InputField
              inline
              label={`Grader ${idx + 1} pattern`}
              placeholder="Regex pattern (defaults to expected output)"
              bind:value={grader.pattern}
            />
          {:else if grader.type === 'json_schema'}
            <TextareaField
              inline
              label={`Grader ${idx + 1} JSON schema`}
              rows={3}
              placeholder="JSON schema"
              bind:value={grader.schemaText}
            />
          {:else if grader.type === 'llm_rubric'}
            <InputField
              inline
              label={`Grader ${idx + 1} rubric`}
              placeholder="Rubric criteria (e.g. Concise and polite)"
              bind:value={grader.rubric}
            />
          {/if}
          {#if graders.length > 1}
            <Button
              variant="quiet"
              data-grader-remove
              srContext={`grader ${grader.name || idx + 1}`}
              onclick={(event) => removeGrader(idx, event.currentTarget)}
            >
              Remove
            </Button>
          {/if}
        </div>
      {/each}
    </div>

    <div class="page-actions">
      <Button
        variant="primary"
        disabled={!canManage || !selectedDatasetId || !primaryRevisionId || !routeSlug || !!busyAction}
        busy={busyAction === 'launch-run'}
        onclick={() => void handleLaunchRun()}
      >
        {compareRevisionId && compareRevisionId !== primaryRevisionId
          ? 'Run side-by-side comparison'
          : 'Run evaluation'}
      </Button>
    </div>
  </div>

  <div class="eval-section stack" bind:this={runsSection}>
    <div class="section-bar">
      <div class="runs-head-title">
        <h4>3. Runs &amp; results</h4>
        {#if pollingActive}
          <span class="polling-pill" data-testid="eval-polling-status">
            <span class={['polling-dot', !pollingPaused && 'polling-dot-active']} aria-hidden="true"></span>
            {pollingPaused ? 'Auto-refresh paused' : `Auto-refreshing every ${EVAL_RUN_POLL_INTERVAL_MS / 1000}s`}
          </span>
        {/if}
      </div>
      <div class="runs-head-actions">
        {#if pollingActive}
          <Button variant="quiet" small data-runs-polling-toggle onclick={togglePolling}>
            {pollingPaused ? 'Resume' : 'Pause'}
          </Button>
        {/if}
        <Button variant="quiet" small data-runs-refresh busy={runsRefreshing} onclick={() => void refreshRuns()}>
          Refresh
        </Button>
      </div>
    </div>
    <span class="sr-only" role="status">{pollingAnnouncement}</span>
    <QueryTable
      query={runsQuery}
      label="Evaluation runs"
      loading="Loading evaluation runs…"
      errorTitle="Could not load evaluation runs"
      keepOnRefreshError
      rows={runs}
      key={(run) => run.id}
      columns={['Run', 'Revision', 'Route', 'Status', 'Pass rate', 'Mean latency', 'Est. cost', 'Actions']}
      compact
      emptyTitle="No evaluation runs yet"
      emptyText="Start an evaluation run above to compare prompt revisions."
    >
      {#snippet row(run)}
        <td>
          <div class="run-primary">
            <strong>{datasetLabel(run.dataset_id)}</strong>
            {#if run.created_at}
              <span class="run-meta">{formatDate(run.created_at)}</span>
            {/if}
            <TruncatedValue value={run.id} display={run.id.slice(0, 8)} label="Run ID" mono class="run-meta" />
          </div>
        </td>
        <td>
          <div class="run-primary">
            <span>{revisionLabel(run.revision_id)}</span>
            <TruncatedValue
              value={run.revision_id}
              display={run.revision_id.slice(0, 8)}
              label="Revision ID"
              mono
              class="run-meta"
            />
          </div>
        </td>
        <td class="mono">{run.route_slug}</td>
        <td><StatusBadge tone={statusTone(run.status)} label={run.status} /></td>
        <td>{passRate(run)}</td>
        <td class="mono">
          {run.mean_latency_ms !== undefined && run.mean_latency_ms !== null
            ? `${Math.round(run.mean_latency_ms)} ms`
            : '—'}
        </td>
        <td class="mono">${run.estimated_cost_usd.toFixed(4)}</td>
        <td class="row-actions">
          <Button
            variant="quiet"
            data-run-inspect={run.id}
            srContext={`${datasetLabel(run.dataset_id)} run ${run.id.slice(0, 8)}`}
            aria-pressed={inspectedRunId === run.id}
            busy={inspectedRunId === run.id && inspectedRunQuery.isFetching}
            onclick={() => inspectRun(run.id, false)}
          >
            Inspect
          </Button>
          <Button
            variant="quiet"
            data-run-compare={run.id}
            srContext={`${datasetLabel(run.dataset_id)} run ${run.id.slice(0, 8)}`}
            disabled={inspectedRunId === run.id}
            aria-pressed={compareRunId === run.id}
            busy={compareRunId === run.id && diffEnabled && runDiffQuery.isFetching}
            onclick={() => inspectRun(run.id, true)}
          >
            Compare
          </Button>
          {#if (run.status === 'queued' || run.status === 'running') && canManage}
            <Button
              variant="quiet"
              srContext={`${datasetLabel(run.dataset_id)} run ${run.id.slice(0, 8)}`}
              busy={busyAction === `cancel:${run.id}`}
              onclick={() => void handleCancelRun(run.id)}
            >
              Cancel
            </Button>
          {/if}
        </td>
      {/snippet}
    </QueryTable>

    {#if diffEnabled && runDiffQuery.isPending}
      <Skeleton label="Loading run comparison…" rows={2} />
    {:else if diffEnabled && runDiffQuery.isError}
      <QueryError query={runDiffQuery} title="Could not load run comparison" />
    {:else if runDiff}
      {@const runA = runDiff.baseline}
      {@const runB = runDiff.candidate}
      <div
        class="subcard stack"
        data-testid="eval-run-comparison"
        use:handoffFocusOnUnmount={{
          container: () => panel,
          target: [`[data-run-compare="${compareRunId}"]`, '[data-runs-refresh]', '[data-eval-refresh]']
        }}
      >
        <div class="section-bar">
          <strong>Side-by-side comparison</strong>
          <Button variant="quiet" small onclick={clearComparison}>Clear comparison</Button>
        </div>
        <div class="graders-badges" data-testid="eval-diff-deltas">
          <StatusBadge
            tone={runDiff.summary.pass_rate_delta !== undefined && runDiff.summary.pass_rate_delta !== null
              ? runDiff.summary.pass_rate_delta > 0
                ? 'success'
                : runDiff.summary.pass_rate_delta < 0
                  ? 'danger'
                  : ''
              : ''}
            label={`Pass rate ${formatPassRateDelta(runDiff.summary.pass_rate_delta)}`}
          />
          <StatusBadge
            tone={runDiff.summary.cost_delta_usd < 0 ? 'success' : runDiff.summary.cost_delta_usd > 0 ? 'warning' : ''}
            label={`Cost ${formatCostDelta(runDiff.summary.cost_delta_usd)}`}
          />
          {#if runDiff.summary.mean_latency_delta_ms !== undefined && runDiff.summary.mean_latency_delta_ms !== null}
            <StatusBadge
              tone={runDiff.summary.mean_latency_delta_ms < 0
                ? 'success'
                : runDiff.summary.mean_latency_delta_ms > 0
                  ? 'warning'
                  : ''}
              label={`Latency ${formatLatencyDelta(runDiff.summary.mean_latency_delta_ms)}`}
            />
          {/if}
          <StatusBadge
            tone={runDiff.summary.regressed > 0 ? 'danger' : ''}
            label={`Regressions: ${runDiff.summary.regressed}`}
          />
          <StatusBadge
            tone={runDiff.summary.improved > 0 ? 'success' : ''}
            label={`Improvements: ${runDiff.summary.improved}`}
          />
          <StatusBadge label={`Unchanged: ${runDiff.summary.unchanged}`} />
          {#if runDiff.summary.unmatched > 0}
            <StatusBadge tone="warning" label={`Unmatched: ${runDiff.summary.unmatched}`} />
          {/if}
        </div>
        <div class="grid-2">
          <div class="compare-slot stack">
            <div class="section-bar">
              <div class="run-heading">
                <strong>Run A · {datasetLabel(runA.dataset_id)}</strong>
                <span>{revisionLabel(runA.revision_id)}</span>
                <TruncatedValue
                  value={runA.revision_id}
                  display={runA.revision_id.slice(0, 8)}
                  label="Run A revision ID"
                  mono
                />
              </div>
              <StatusBadge tone={statusTone(runA.status)} label={runA.status} />
            </div>
            <div class="run-meta">
              {#if runA.created_at}{formatDate(runA.created_at)} ·
              {/if}
              <TruncatedValue value={runA.id} display={runA.id.slice(0, 8)} label="Run A ID" mono />
            </div>
            <dl class="compare-metrics">
              <div>
                <dt>Pass rate</dt>
                <dd class="mono">{passRate(runA)}</dd>
              </div>
              <div>
                <dt>Est. cost</dt>
                <dd class="mono">${runA.estimated_cost_usd.toFixed(4)}</dd>
              </div>
              <div>
                <dt>Mean latency</dt>
                <dd class="mono">
                  {runA.mean_latency_ms !== undefined && runA.mean_latency_ms !== null
                    ? `${Math.round(runA.mean_latency_ms)} ms`
                    : '—'}
                </dd>
              </div>
            </dl>
          </div>
          <div class="compare-slot stack">
            <div class="section-bar">
              <div class="run-heading">
                <strong>Run B · {datasetLabel(runB.dataset_id)}</strong>
                <span>{revisionLabel(runB.revision_id)}</span>
                <TruncatedValue
                  value={runB.revision_id}
                  display={runB.revision_id.slice(0, 8)}
                  label="Run B revision ID"
                  mono
                />
              </div>
              <StatusBadge tone={statusTone(runB.status)} label={runB.status} />
            </div>
            <div class="run-meta">
              {#if runB.created_at}{formatDate(runB.created_at)} ·
              {/if}
              <TruncatedValue value={runB.id} display={runB.id.slice(0, 8)} label="Run B ID" mono />
            </div>
            <dl class="compare-metrics">
              <div>
                <dt>Pass rate</dt>
                <dd class="mono">{passRate(runB)}</dd>
              </div>
              <div>
                <dt>Est. cost</dt>
                <dd class="mono">${runB.estimated_cost_usd.toFixed(4)}</dd>
              </div>
              <div>
                <dt>Mean latency</dt>
                <dd class="mono">
                  {runB.mean_latency_ms !== undefined && runB.mean_latency_ms !== null
                    ? `${Math.round(runB.mean_latency_ms)} ms`
                    : '—'}
                </dd>
              </div>
            </dl>
          </div>
        </div>

        <div class="section-bar">
          <SegmentedRadioGroup
            label="Filter diff items"
            hideLabel
            name={diffFilterGroupName}
            value={diffFilter}
            items={diffFilterOptions}
            onChange={(next) => (diffFilter = next as EvalRunDiffStatus)}
          />
        </div>
        {#if filteredDiffItems.length === 0}
          <p class="section-help">No items match the selected filter.</p>
        {:else}
          <div class="results-list" data-testid="eval-diff-items">
            {#each filteredDiffItems as item (item.item_id)}
              <div class="result-card stack" data-testid="eval-diff-item" data-classification={item.classification}>
                <div class="section-bar">
                  <div class="run-heading">
                    <StatusBadge
                      tone={diffClassTone(item.classification)}
                      label={diffClassLabel(item.classification)}
                    />
                    <TruncatedValue
                      value={item.item_id}
                      display={`Item ${item.item_id.slice(0, 8)}`}
                      label="Dataset item ID"
                      mono
                      class="run-meta"
                    />
                  </div>
                  <div class="graders-badges">
                    {#if item.latency_delta_ms !== undefined && item.latency_delta_ms !== null}
                      <span class="run-meta mono">Latency {formatLatencyDelta(item.latency_delta_ms)}</span>
                    {/if}
                    {#if item.cost_delta_usd !== undefined && item.cost_delta_usd !== null}
                      <span class="run-meta mono">Cost {formatCostDelta(item.cost_delta_usd)}</span>
                    {/if}
                  </div>
                </div>
                {#if item.input}
                  <div class="diff-input"><strong>Input:</strong> {item.input}</div>
                {/if}
                <div class="grid-3">
                  <div>
                    {#if item.baseline_status && item.candidate_status && item.baseline_expected_output !== item.candidate_expected_output}
                      <div class="section-help">Run A expected output</div>
                      <CodeBlock label="Run A expected output">{item.baseline_expected_output || '—'}</CodeBlock>
                      <div class="section-help">Run B expected output</div>
                      <CodeBlock label="Run B expected output">{item.candidate_expected_output || '—'}</CodeBlock>
                    {:else}
                      <div class="section-help">Expected output</div>
                      <CodeBlock label="Expected output">
                        {item.baseline_expected_output || item.candidate_expected_output || '—'}
                      </CodeBlock>
                    {/if}
                  </div>
                  <div>
                    <div class="section-bar">
                      <span class="section-help">Run A output</span>
                      {#if item.baseline_status}
                        <StatusBadge tone={statusTone(item.baseline_status)} label={item.baseline_status} />
                      {/if}
                    </div>
                    <CodeBlock label="Run A output">{item.baseline_output || item.baseline_error || '—'}</CodeBlock>
                  </div>
                  <div>
                    <div class="section-bar">
                      <span class="section-help">Run B output</span>
                      {#if item.candidate_status}
                        <StatusBadge tone={statusTone(item.candidate_status)} label={item.candidate_status} />
                      {/if}
                    </div>
                    <CodeBlock label="Run B output">{item.candidate_output || item.candidate_error || '—'}</CodeBlock>
                  </div>
                </div>
                {#if item.graders.length > 0}
                  <div class="graders-badges">
                    {#each item.graders as gr, idx (idx)}
                      <StatusBadge tone={graderDeltaTone(gr)} label={formatGraderDelta(gr)} />
                    {/each}
                  </div>
                {/if}
              </div>
            {/each}
          </div>
        {/if}
      </div>
    {:else if !diffEnabled && compareRunId}
      <div
        class="subcard stack"
        data-testid="eval-run-comparison"
        use:handoffFocusOnUnmount={{
          container: () => panel,
          target: [`[data-run-compare="${compareRunId}"]`, '[data-runs-refresh]', '[data-eval-refresh]']
        }}
      >
        <div class="section-bar">
          <strong>Side-by-side comparison</strong>
          <Button variant="quiet" small onclick={clearComparison}>Clear comparison</Button>
        </div>
        <div class="grid-2">
          <div class="compare-slot stack">
            {#if singleCompareRun}
              <div class="section-bar">
                <div class="run-heading">
                  <strong>Run A · {datasetLabel(singleCompareRun.dataset_id)}</strong>
                  <span>{revisionLabel(singleCompareRun.revision_id)}</span>
                  <TruncatedValue
                    value={singleCompareRun.revision_id}
                    display={singleCompareRun.revision_id.slice(0, 8)}
                    label="Run A revision ID"
                    mono
                  />
                </div>
                <StatusBadge tone={statusTone(singleCompareRun.status)} label={singleCompareRun.status} />
              </div>
              <div class="run-meta">
                {#if singleCompareRun.created_at}{formatDate(singleCompareRun.created_at)} ·
                {/if}
                <TruncatedValue
                  value={singleCompareRun.id}
                  display={singleCompareRun.id.slice(0, 8)}
                  label="Run A ID"
                  mono
                />
              </div>
              <dl class="compare-metrics">
                <div>
                  <dt>Pass rate</dt>
                  <dd class="mono">{passRate(singleCompareRun)}</dd>
                </div>
                <div>
                  <dt>Est. cost</dt>
                  <dd class="mono">${singleCompareRun.estimated_cost_usd.toFixed(4)}</dd>
                </div>
                <div>
                  <dt>Mean latency</dt>
                  <dd class="mono">
                    {singleCompareRun.mean_latency_ms !== undefined && singleCompareRun.mean_latency_ms !== null
                      ? `${Math.round(singleCompareRun.mean_latency_ms)} ms`
                      : '—'}
                  </dd>
                </div>
              </dl>
            {:else}
              <div class="run-heading">
                <strong>Run A · {compareRunId.slice(0, 8)}</strong>
              </div>
            {/if}
          </div>
          <div class="compare-slot compare-slot-empty stack" data-testid="eval-comparison-empty-slot">
            <strong>Run B · Select a second run</strong>
            <p class="section-help">
              Select <strong>Compare</strong> or <strong>Inspect</strong> on another run row above to view side-by-side metrics
              and item-level diffs.
            </p>
          </div>
        </div>
      </div>
    {/if}

    {#if inspectedRunId && inspectedRunQuery.isPending}
      <Skeleton label="Loading evaluation run details…" rows={2} />
    {:else if inspectedRunId && inspectedRunQuery.isError}
      <QueryError query={inspectedRunQuery} title="Could not load evaluation run details" />
    {:else if inspectedRun}
      <div
        class="subcard stack"
        data-testid="eval-run-detail"
        use:handoffFocusOnUnmount={{
          container: () => panel,
          target: [`[data-run-inspect="${inspectedRunId}"]`, '[data-runs-refresh]', '[data-eval-refresh]']
        }}
      >
        <div class="section-bar">
          <div class="run-heading">
            <strong>{datasetLabel(inspectedRun.dataset_id)}</strong>
            <span>· {revisionLabel(inspectedRun.revision_id)}</span>
            <TruncatedValue
              value={inspectedRun.revision_id}
              display={inspectedRun.revision_id.slice(0, 8)}
              label="Revision ID"
              mono
            />
            {#if inspectedRun.created_at}
              <span class="run-meta">· {formatDate(inspectedRun.created_at)}</span>
            {/if}
            <TruncatedValue
              value={inspectedRun.id}
              display={`Run ${inspectedRun.id.slice(0, 8)}`}
              label="Run ID"
              mono
              class="run-meta"
            />
          </div>
          <div class="row-actions">
            <Button
              variant="quiet"
              data-export-run-csv
              busy={runExport.busy('csv')}
              disabled={runExport.busy('csv')}
              onclick={() => handleExportRun('csv')}
            >
              Export CSV
            </Button>
            <Button
              variant="quiet"
              data-export-run-jsonl
              busy={runExport.busy('jsonl')}
              disabled={runExport.busy('jsonl')}
              onclick={() => handleExportRun('jsonl')}
            >
              Export JSONL
            </Button>
            <Button
              variant="quiet"
              busy={inspectedRunQuery.isFetching}
              disabled={inspectedRunQuery.isFetching}
              onclick={() => {
                void inspectedRunQuery.refetch();
                refetchDiff();
              }}
            >
              Refresh run
            </Button>
            <Button variant="quiet" onclick={closeRunDetail}>Close</Button>
          </div>
        </div>
        {#if runExport.hasErrors}
          <div use:handoffFocusOnUnmount={{ target: '[data-export-run-csv]' }}>
            <Callout tone="danger">
              {runExport.errors.map((entry) => entry.message).join(' ')}
              {#snippet actions()}<Button small variant="quiet" onclick={() => runExport.dismiss()}>
                  Dismiss
                </Button>{/snippet}
            </Callout>
          </div>
        {/if}
        {#if inspectedRun.error_message}
          <Callout tone="warning">{inspectedRun.error_message}</Callout>
        {/if}
        {#if inspectedRunActive}
          <div class="run-progress-banner" data-testid="eval-run-progress">
            <span class={['polling-dot', !pollingPaused && 'polling-dot-active']} aria-hidden="true"></span>
            <span>{activeRunProgressText(inspectedRun)}</span>
          </div>
        {/if}
        {#if inspectedRun.results.length === 0 && !inspectedRunActive}
          <p class="section-help">No item results recorded yet.</p>
        {:else if inspectedRun.results.length > 0}
          <div class="results-list">
            {#each inspectedRun.results as res (res.id)}
              <div class="result-card stack">
                <div class="section-bar">
                  <StatusBadge tone={statusTone(res.status)} label={res.status} />
                  <span class="mono">
                    {res.latency_ms !== null && res.latency_ms !== undefined ? `${res.latency_ms} ms` : '—'}
                  </span>
                </div>
                <div class="grid-2">
                  <div>
                    <div class="section-help">Expected</div>
                    <CodeBlock label="Expected output">{res.expected_output || '—'}</CodeBlock>
                  </div>
                  <div>
                    <div class="section-help">Actual output</div>
                    <CodeBlock label="Actual output">{res.output_text || res.error_message || '—'}</CodeBlock>
                  </div>
                </div>
                {#if res.grader_results.length > 0}
                  <div class="graders-badges">
                    {#each res.grader_results as gr, idx (idx)}
                      <StatusBadge
                        tone={gr.passed ? 'success' : 'danger'}
                        label={`${gr.name}: ${gr.passed ? 'pass' : 'fail'} (${gr.score.toFixed(2)})`}
                      />
                    {/each}
                  </div>
                {/if}
              </div>
            {/each}
          </div>
        {/if}
      </div>
    {/if}
  </div>
</div>

<style>
  .eval-panel {
    border-top: 1px solid var(--border);
    padding-top: var(--space);
  }
  .eval-head,
  .section-bar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-tight);
    flex-wrap: wrap;
  }
  .eval-section {
    padding: var(--space);
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
  }
  .subcard {
    padding: var(--space);
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface-subtle);
  }
  .row-inline {
    display: flex;
    align-items: flex-end;
    gap: var(--space-tight);
    flex-wrap: wrap;
  }
  .grow {
    flex: 1 1 14rem;
  }
  .grid-2 {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(14rem, 1fr));
    gap: var(--space-tight);
  }
  .grid-3 {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(13rem, 1fr));
    gap: var(--space-tight);
  }
  .diff-input {
    font-size: var(--text-body-sm);
  }
  .grader-row {
    display: flex;
    align-items: center;
    gap: var(--space-tight);
    flex-wrap: wrap;
  }
  .items-toolbar {
    display: flex;
    align-items: center;
    gap: var(--space-tight);
    margin-top: var(--space-tight);
    flex-wrap: wrap;
  }
  .items-empty {
    margin-top: var(--space-tight);
  }
  .items-pagination {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-tight);
    flex-wrap: wrap;
    margin-top: var(--space-tight);
  }
  .items-pagination-actions {
    display: inline-flex;
    align-items: center;
    gap: var(--space-tight);
  }
  .items-range {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    font-variant-numeric: tabular-nums;
  }
  .items-list,
  .results-list {
    display: flex;
    flex-direction: column;
    gap: var(--space-tight);
    margin-top: var(--space-tight);
  }
  .item-row {
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    gap: var(--space-tight);
    padding: var(--space-tight);
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    font-size: var(--text-body-sm);
  }
  .result-card {
    padding: var(--space-tight);
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
  }
  .graders-badges {
    display: flex;
    gap: var(--space-tight);
    flex-wrap: wrap;
  }
  .row-actions {
    display: inline-flex;
    gap: calc(var(--space-tight) / 2);
  }
  .row-actions :global(.button[aria-pressed='true']) {
    border-color: var(--border-selected);
    background: var(--surface-selected);
    color: var(--foreground);
    font-weight: 600;
  }
  .runs-head-title {
    display: flex;
    align-items: center;
    gap: var(--space-tight);
    flex-wrap: wrap;
  }
  .runs-head-actions {
    display: inline-flex;
    align-items: center;
    gap: calc(var(--space-tight) / 2);
  }
  .polling-pill {
    display: inline-flex;
    align-items: center;
    gap: 0.375rem;
    padding: 0.125rem 0.5rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface-subtle);
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    line-height: 1.4;
  }
  .polling-dot {
    width: 0.45rem;
    height: 0.45rem;
    border-radius: var(--radius-pill);
    background: var(--foreground-muted);
    flex: none;
  }
  .polling-dot-active {
    background: var(--success);
  }
  .run-progress-banner {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    padding: 0.625rem 0.875rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface);
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
  }
  .compare-slot {
    padding: var(--space-tight);
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface);
  }
  .compare-slot-empty {
    border-style: dashed;
    justify-content: center;
  }
  .compare-metrics {
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
    margin: 0;
    font-size: var(--text-body-sm);
  }
  .compare-metrics > div {
    display: flex;
    justify-content: space-between;
    gap: var(--space-tight);
  }
  .compare-metrics dt {
    color: var(--foreground-muted);
  }
  .compare-metrics dd {
    margin: 0;
    font-variant-numeric: tabular-nums;
  }
  .run-primary {
    display: flex;
    flex-direction: column;
    align-items: flex-start;
    gap: 0.125rem;
  }
  .run-heading {
    display: flex;
    flex-wrap: wrap;
    align-items: baseline;
    gap: 0.35rem;
  }
  .run-meta {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
</style>
