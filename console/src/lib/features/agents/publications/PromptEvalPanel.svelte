<script lang="ts">
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import { routeQueries, selectActiveRoutes } from '#lib/domain/routes/api.js';
  import { parseJsonObject } from '#lib/editing/json.js';
  import { errorMessage } from '#lib/management/http.js';
  import {
    cancelEvalRun,
    createEvalDataset,
    createEvalDatasetItem,
    createEvalRun,
    deleteEvalDatasetItem,
    evalKeys,
    evalQueries,
    type EvalDataset,
    type EvalDatasetItem,
    type EvalGraderConfig,
    type EvalRun,
    type EvalRunDetail
  } from './evalApi.js';
  import type { Publication, RevisionSummary } from './publicationApi.js';

  type GraderDraft = EvalGraderConfig & { schemaText?: string };

  let {
    publication,
    revisions,
    canManage
  }: { publication: Publication; revisions: readonly RevisionSummary[]; canManage: boolean } = $props();

  const queryClient = useQueryClient();

  const routes = createQuery(() => ({ ...routeQueries.all(), select: selectActiveRoutes, notifyOnChangeProps: 'all' }));

  let selectedDatasetId = $state('');
  let inspectedRunId = $state('');
  let compareRunId = $state('');
  let itemsContainer = $state<HTMLDivElement | null>(null);
  let gradersContainer = $state<HTMLDivElement | null>(null);

  let busyAction = $state('');
  let error = $state('');

  // New dataset form
  let showNewDataset = $state(false);
  let newDatasetName = $state('');
  let newDatasetDesc = $state('');

  // New item form
  let showNewItem = $state(false);
  let newItemInput = $state('');
  let newItemVariables = $state('{}');
  let newItemExpected = $state('');

  // Run launcher config
  let primaryRevisionId = $state('');
  let compareRevisionId = $state('');
  let routeSlug = $state('');
  let maxItems = $state('50');
  let maxCostUsd = $state('1.00');
  let graders = $state<GraderDraft[]>([
    { name: 'expected_match', type: 'substring', case_sensitive: false, trim_whitespace: true }
  ]);

  const datasetsQuery = createQuery(() => ({
    ...evalQueries.datasets(publication.project_id),
    notifyOnChangeProps: 'all'
  }));

  const datasetItemsQuery = createQuery(() => ({
    ...evalQueries.datasetItems(selectedDatasetId),
    enabled: Boolean(selectedDatasetId),
    notifyOnChangeProps: 'all'
  }));

  const runsQuery = createQuery(() => ({ ...evalQueries.runs(publication.id), notifyOnChangeProps: 'all' }));

  const inspectedRunQuery = createQuery(() => ({
    ...evalQueries.run(inspectedRunId),
    enabled: Boolean(inspectedRunId),
    notifyOnChangeProps: 'all'
  }));

  const compareRunQuery = createQuery(() => ({
    ...evalQueries.run(compareRunId),
    enabled: Boolean(compareRunId),
    notifyOnChangeProps: 'all'
  }));

  const datasets = $derived(datasetsQuery.data?.items ?? []);
  const datasetItems = $derived(selectedDatasetId ? (datasetItemsQuery.data?.items ?? []) : []);
  const runs = $derived(runsQuery.data?.items ?? []);
  const inspectedRun = $derived(inspectedRunId ? (inspectedRunQuery.data ?? null) : null);
  const compareRun = $derived(compareRunId ? (compareRunQuery.data ?? null) : null);
  const refreshing = $derived(
    datasetsQuery.isFetching || runsQuery.isFetching || (Boolean(selectedDatasetId) && datasetItemsQuery.isFetching)
  );

  const datasetOptions = $derived(
    datasets.map((ds) => ({ value: ds.id, label: `${ds.name} (${ds.item_count} items)` }))
  );
  const revisionOptions = $derived(
    revisions.map((rev, i) => ({
      value: rev.id,
      label: i === 0 ? `Latest (${rev.id.slice(0, 8)})` : `Rev -${i} (${rev.id.slice(0, 8)})`
    }))
  );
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
    if (!revisions.some((rev) => rev.id === primaryRevisionId)) {
      primaryRevisionId = revisions[0]?.id ?? '';
    }
  });

  $effect(() => {
    if (!routeOptions.some((option) => option.value === routeSlug)) {
      routeSlug = routeOptions[0]?.value ?? '';
    }
  });

  $effect(() => {
    if (datasetsQuery.isSuccess && !datasets.some((dataset) => dataset.id === selectedDatasetId)) {
      selectedDatasetId = datasets[0]?.id ?? '';
    }
  });

  async function refreshAll() {
    const tasks: Promise<unknown>[] = [datasetsQuery.refetch(), runsQuery.refetch()];
    if (selectedDatasetId) {
      tasks.push(datasetItemsQuery.refetch());
    }
    await Promise.all(tasks);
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
      queryClient.setQueryData<{ items: EvalDataset[] }>(evalKeys.datasets(publication.project_id), (old) => ({
        items: [created, ...(old?.items ?? [])]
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
    if (!selectedDatasetId || busyAction) return;
    const parsedVars = parseJsonObject(newItemVariables.trim() || '{}');
    if (!parsedVars) {
      error = 'Variables must be a JSON object.';
      return;
    }
    const datasetId = selectedDatasetId;
    busyAction = 'add-item';
    error = '';
    try {
      const created = await createEvalDatasetItem(
        datasetId,
        { input: newItemInput, variables: parsedVars, expected_output: newItemExpected },
        crypto.randomUUID()
      );
      queryClient.setQueryData<{ items: EvalDatasetItem[] }>(evalKeys.datasetItems(datasetId), (old) => ({
        items: [...(old?.items ?? []), created]
      }));
      queryClient.setQueryData<{ items: EvalDataset[] }>(evalKeys.datasets(publication.project_id), (old) =>
        old
          ? {
              ...old,
              items: old.items.map((ds) => (ds.id === datasetId ? { ...ds, item_count: ds.item_count + 1 } : ds))
            }
          : old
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

  async function handleDeleteItem(itemId: string, idx: number) {
    if (!selectedDatasetId || busyAction) return;
    const datasetId = selectedDatasetId;
    busyAction = `delete-item:${itemId}`;
    error = '';
    try {
      await deleteEvalDatasetItem(datasetId, itemId, crypto.randomUUID());
      queryClient.setQueryData<{ items: EvalDatasetItem[] }>(evalKeys.datasetItems(datasetId), (old) => ({
        items: (old?.items ?? []).filter((item) => item.id !== itemId)
      }));
      queryClient.setQueryData<{ items: EvalDataset[] }>(evalKeys.datasets(publication.project_id), (old) =>
        old
          ? {
              ...old,
              items: old.items.map((ds) =>
                ds.id === datasetId ? { ...ds, item_count: Math.max(0, ds.item_count - 1) } : ds
              )
            }
          : old
      );
      void focusAfterRemoval({
        index: idx,
        container: itemsContainer,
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

  function removeGrader(index: number) {
    graders = graders.filter((_, i) => i !== index);
    void focusAfterRemoval({
      index,
      container: gradersContainer,
      getItems: () => gradersContainer?.querySelectorAll<HTMLElement>('[data-grader-remove]') ?? null
    });
  }

  function handleGraderTypeChange(index: number, nextType: EvalGraderConfig['type']) {
    const current = graders[index];
    if (!current) return;
    graders[index] = {
      name: current.name,
      type: nextType,
      ...(nextType === 'exact_match' || nextType === 'substring'
        ? { case_sensitive: current.case_sensitive ?? false, trim_whitespace: current.trim_whitespace ?? true }
        : {}),
      ...(nextType === 'regex' && current.case_sensitive !== undefined
        ? { case_sensitive: current.case_sensitive }
        : {})
    };
  }

  function serializeGrader(grader: GraderDraft): { ok: true; config: EvalGraderConfig } | { ok: false; error: string } {
    const base = { name: grader.name, type: grader.type };
    switch (grader.type) {
      case 'exact_match':
        return {
          ok: true,
          config: {
            ...base,
            ...(grader.case_sensitive !== undefined ? { case_sensitive: grader.case_sensitive } : {}),
            ...(grader.trim_whitespace !== undefined ? { trim_whitespace: grader.trim_whitespace } : {})
          }
        };
      case 'substring':
        return {
          ok: true,
          config: {
            ...base,
            ...(grader.value ? { value: grader.value } : {}),
            ...(grader.case_sensitive !== undefined ? { case_sensitive: grader.case_sensitive } : {}),
            ...(grader.trim_whitespace !== undefined ? { trim_whitespace: grader.trim_whitespace } : {})
          }
        };
      case 'regex':
        return {
          ok: true,
          config: {
            ...base,
            ...(grader.pattern ? { pattern: grader.pattern } : {}),
            ...(grader.case_sensitive !== undefined ? { case_sensitive: grader.case_sensitive } : {})
          }
        };
      case 'json_schema': {
        const schema = parseJsonObject(grader.schemaText ?? '');
        if (!schema) {
          return { ok: false, error: 'Enter a JSON schema object for ' + grader.name + '.' };
        }
        return { ok: true, config: { ...base, schema } };
      }
      case 'llm_rubric':
        return {
          ok: true,
          config: {
            ...base,
            ...(grader.rubric ? { rubric: grader.rubric } : {}),
            ...(grader.judge_route ? { judge_route: grader.judge_route } : {})
          }
        };
    }
  }

  function inspectRun(runId: string, asCompare: boolean) {
    if (asCompare) {
      if (compareRunId === runId) {
        void compareRunQuery.refetch();
      } else {
        compareRunId = runId;
      }
    } else {
      if (inspectedRunId === runId) {
        void inspectedRunQuery.refetch();
      } else {
        inspectedRunId = runId;
      }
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
      const serialized = serializeGrader(grader);
      if (!serialized.ok) {
        error = serialized.error;
        return;
      }
      configs.push(serialized.config);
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
      let failureCause: unknown = null;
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
          queryClient.setQueryData<{ items: EvalRun[] }>(evalKeys.runs(publication.id), (old) => ({
            items: [run, ...(old?.items ?? [])]
          }));
        } catch (cause) {
          failedRevisionId = revId;
          failureCause = cause;
          break;
        }
      }

      if (createdRuns.length > 0) {
        compareRunId = '';
        inspectRun(createdRuns[0].id, false);
        if (createdRuns[1]) {
          inspectRun(createdRuns[1].id, true);
        }
      }

      if (failedRevisionId) {
        const detail = errorMessage(failureCause, 'Failed to start evaluation run.');
        if (createdRuns.length > 0) {
          const created = createdRuns[0];
          error = `Started run ${created.id.slice(0, 8)} for revision ${created.revision_id.slice(0, 8)}, but failed to start comparison run for revision ${failedRevisionId.slice(0, 8)}: ${detail}`;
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

  async function handleCancelRun(runId: string) {
    if (busyAction) return;
    busyAction = `cancel:${runId}`;
    error = '';
    try {
      const updated = await cancelEvalRun(runId, crypto.randomUUID());
      queryClient.setQueryData<{ items: EvalRun[] }>(evalKeys.runs(publication.id), (old) =>
        old ? { ...old, items: old.items.map((r) => (r.id === updated.id ? updated : r)) } : old
      );
      queryClient.setQueryData<EvalRunDetail>(evalKeys.run(updated.id), (old) => (old ? { ...old, ...updated } : old));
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
    if (status === 'cancelled') return 'warning';
    return '';
  }

  function passRate(run: EvalRun): string {
    if (!run.total_items) return '—';
    return `${Math.round((run.passed_items / run.total_items) * 100)}% (${run.passed_items}/${run.total_items})`;
  }
</script>

<div class="stack eval-panel" data-testid="prompt-eval-panel">
  <div class="eval-head">
    <h3>Evaluation runner</h3>
    <Button variant="quiet" busy={refreshing} disabled={refreshing} onclick={() => void refreshAll()}>Refresh</Button>
  </div>
  <p class="section-help">
    Run project evaluation datasets against any published prompt revision (or compare two revisions side-by-side) using
    deterministic and rubric graders within strict item and cost bounds.
  </p>

  {#if error}
    <Callout tone="danger">
      {error}
      {#snippet actions()}
        <Button small variant="quiet" onclick={() => (error = '')}>Dismiss</Button>
      {/snippet}
    </Callout>
  {/if}

  <div class="eval-section stack">
    <div class="section-bar">
      <h4>1. Dataset &amp; test cases</h4>
      {#if canManage}
        <Button variant="quiet" onclick={() => (showNewDataset = !showNewDataset)}>
          {showNewDataset ? 'Cancel' : 'New dataset'}
        </Button>
      {/if}
    </div>

    {#if datasetsQuery.isError}
      <QueryError query={datasetsQuery} title="Failed to load evaluation datasets" />
    {/if}

    {#if showNewDataset}
      <div class="subcard stack">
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
          placeholder="Choose a dataset…"
          options={datasetOptions}
          bind:value={selectedDatasetId}
        />
      </div>
      {#if selectedDatasetId && canManage}
        <Button variant="quiet" onclick={() => (showNewItem = !showNewItem)}>
          {showNewItem ? 'Close' : 'Add test case'}
        </Button>
      {/if}
    </div>

    {#if showNewItem && selectedDatasetId}
      <div class="subcard stack">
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

    {#if selectedDatasetId && datasetItemsQuery.isPending}
      <Skeleton inline label="Loading dataset test cases…" />
    {:else if selectedDatasetId && datasetItemsQuery.isError}
      <QueryError query={datasetItemsQuery} title="Failed to load dataset test cases" />
    {:else if selectedDatasetId && datasetItems.length > 0}
      <details>
        <summary>{datasetItems.length} test case{datasetItems.length === 1 ? '' : 's'} in selected dataset</summary>
        <div class="items-list" bind:this={itemsContainer}>
          {#each datasetItems as item, idx (item.id)}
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
                  srContext={`test case ${idx + 1}`}
                  busy={busyAction === `delete-item:${item.id}`}
                  disabled={!!busyAction}
                  onclick={() => void handleDeleteItem(item.id, idx)}
                >
                  Delete
                </Button>
              {/if}
            </div>
          {/each}
        </div>
      </details>
    {/if}
  </div>

  <div class="eval-section stack">
    <h4>2. Launch run</h4>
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
      <div class="stack">
        {#if routes.isPending}
          <Skeleton inline label="Loading active routes…" />
        {:else if routes.isError}
          <QueryError query={routes} title="Failed to load active routes" />
        {:else}
          <SelectField label="Route" placeholder="Select route…" options={routeOptions} bind:value={routeSlug} />
        {/if}
      </div>
      <div class="row-inline">
        <InputField label="Max items" bind:value={maxItems} />
        <InputField label="Max cost (USD)" bind:value={maxCostUsd} />
      </div>
    </div>

    <div class="stack" bind:this={gradersContainer}>
      <div class="section-bar">
        <strong>Graders</strong>
        <Button variant="quiet" disabled={graders.length >= 16} onclick={addGrader}>Add grader</Button>
      </div>
      {#each graders as grader, idx (idx)}
        <div class="grader-row">
          <InputField inline label={`Grader ${idx + 1} name`} placeholder="Grader name" bind:value={grader.name} />
          <SelectField
            inline
            label={`Grader ${idx + 1} type`}
            options={graderTypeOptions}
            bind:value={grader.type}
            onchange={(event) => handleGraderTypeChange(idx, event.currentTarget.value as EvalGraderConfig['type'])}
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
              onclick={() => removeGrader(idx)}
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

  <div class="eval-section stack">
    <h4>3. Runs &amp; results</h4>
    <QueryTable
      query={runsQuery}
      label="Evaluation runs"
      loading="Loading evaluation runs…"
      errorTitle="Failed to load evaluation runs"
      keepOnRefreshError
      rows={runs}
      key={(run) => run.id}
      columns={['Run', 'Revision', 'Route', 'Status', 'Pass rate', 'Mean latency', 'Est. cost', 'Actions']}
      compact
      emptyTitle="No evaluation runs yet"
      emptyText="Start an evaluation run above to compare prompt revisions."
    >
      {#snippet row(run)}
        <td class="mono">{run.id.slice(0, 8)}</td>
        <td class="mono">{run.revision_id.slice(0, 8)}</td>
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
            srContext={`run ${run.id.slice(0, 8)}`}
            busy={inspectedRunId === run.id && inspectedRunQuery.isFetching}
            onclick={() => inspectRun(run.id, false)}
          >
            Inspect
          </Button>
          <Button
            variant="quiet"
            srContext={`run ${run.id.slice(0, 8)}`}
            busy={compareRunId === run.id && compareRunQuery.isFetching}
            onclick={() => inspectRun(run.id, true)}
          >
            Compare
          </Button>
          {#if (run.status === 'queued' || run.status === 'running') && canManage}
            <Button
              variant="quiet"
              srContext={`run ${run.id.slice(0, 8)}`}
              busy={busyAction === `cancel:${run.id}`}
              onclick={() => void handleCancelRun(run.id)}
            >
              Cancel
            </Button>
          {/if}
        </td>
      {/snippet}
    </QueryTable>

    {#if inspectedRunId && compareRunId && inspectedRunId !== compareRunId}
      {#if compareRunQuery.isPending}
        <Skeleton label="Loading comparison run details…" rows={2} />
      {:else if compareRunQuery.isError && !compareRun}
        <QueryError query={compareRunQuery} title="Failed to load comparison run" />
      {:else if inspectedRun && compareRun}
        <div class="subcard stack" data-testid="eval-run-comparison">
          <strong>Side-by-side comparison</strong>
          {#if compareRunQuery.isRefetchError}
            <QueryError query={compareRunQuery} title="Comparison run didn’t refresh" />
          {/if}
          <div class="grid-2">
            <div>
              <div><strong>Run A ({inspectedRun.revision_id.slice(0, 8)})</strong></div>
              <div>Pass rate: {passRate(inspectedRun)}</div>
              <div>Cost: ${inspectedRun.estimated_cost_usd.toFixed(4)}</div>
            </div>
            <div>
              <div><strong>Run B ({compareRun.revision_id.slice(0, 8)})</strong></div>
              <div>Pass rate: {passRate(compareRun)}</div>
              <div>Cost: ${compareRun.estimated_cost_usd.toFixed(4)}</div>
            </div>
          </div>
        </div>
      {/if}
    {/if}

    {#if inspectedRunId}
      {#if inspectedRunQuery.isPending}
        <Skeleton label="Loading evaluation run details…" rows={3} />
      {:else if inspectedRunQuery.isError && !inspectedRun}
        <QueryError query={inspectedRunQuery} title="Failed to load evaluation run details" />
      {:else if inspectedRun}
        <div class="subcard stack" data-testid="eval-run-detail">
          <div class="section-bar">
            <strong>Run {inspectedRun.id.slice(0, 8)} — Revision {inspectedRun.revision_id.slice(0, 8)}</strong>
            <Button
              variant="quiet"
              busy={inspectedRunQuery.isFetching}
              disabled={inspectedRunQuery.isFetching}
              onclick={() => void inspectedRunQuery.refetch()}
            >
              Refresh run
            </Button>
          </div>
          {#if inspectedRunQuery.isRefetchError}
            <QueryError query={inspectedRunQuery} title="Run details didn’t refresh" />
          {/if}
          {#if inspectedRun.error_message}
            <Callout tone="warning">{inspectedRun.error_message}</Callout>
          {/if}
          {#if inspectedRun.results.length === 0}
            <p class="section-help">No item results recorded yet.</p>
          {:else}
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
                      {#each res.grader_results as gr (gr.name)}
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
    {/if}
  </div>
</div>

<style>
  .eval-panel {
    border-top: 1px solid var(--border);
    padding-top: 1rem;
  }
  .eval-head,
  .section-bar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem;
    flex-wrap: wrap;
  }
  .eval-section {
    padding: 0.75rem;
    border: 1px solid var(--border);
    border-radius: 0.5rem;
  }
  .subcard {
    padding: 0.75rem;
    border: 1px solid var(--border);
    border-radius: 0.375rem;
    background: var(--surface-subtle);
  }
  .row-inline {
    display: flex;
    align-items: flex-end;
    gap: 0.5rem;
    flex-wrap: wrap;
  }
  .grow {
    flex: 1 1 14rem;
  }
  .grid-2 {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(14rem, 1fr));
    gap: 0.75rem;
  }
  .grader-row {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    flex-wrap: wrap;
  }
  .items-list,
  .results-list {
    display: flex;
    flex-direction: column;
    gap: 0.5rem;
    margin-top: 0.5rem;
  }
  .item-row {
    display: flex;
    justify-content: space-between;
    align-items: flex-start;
    gap: 0.75rem;
    padding: 0.5rem;
    border: 1px solid var(--border);
    border-radius: 0.375rem;
    font-size: 0.875rem;
  }
  .result-card {
    padding: 0.65rem;
    border: 1px solid var(--border);
    border-radius: 0.375rem;
  }
  .graders-badges {
    display: flex;
    gap: 0.4rem;
    flex-wrap: wrap;
  }
  .row-actions {
    display: inline-flex;
    gap: 0.25rem;
  }
</style>
