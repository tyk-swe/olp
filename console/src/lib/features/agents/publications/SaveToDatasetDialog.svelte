<script lang="ts">
  import { tick } from 'svelte';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { listProjects, type Project } from '#lib/domain/projects/api.js';
  import { errorMessage } from '#lib/management/http.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { createEvalDataset, createEvalDatasetItem, listEvalDatasets, type EvalDataset } from './evalApi.js';

  let {
    title = 'Save to evaluation dataset',
    description = 'Dataset readers can see this test case and its source details after the captured payload expires.',
    projectId = '',
    initialInput = '',
    initialExpectedOutput = '',
    initialVariables = {},
    metadata = {},
    loadingPayload = false,
    payloadError = '',
    onSaved,
    onClose
  }: {
    title?: string;
    description?: string;
    projectId?: string;
    initialInput?: string;
    initialExpectedOutput?: string;
    initialVariables?: Record<string, unknown>;
    metadata?: Record<string, unknown>;
    loadingPayload?: boolean;
    payloadError?: string;
    onSaved?: (datasetId: string) => void;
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
  let inputDraft = $state('');
  let expectedOutputDraft = $state('');
  let saving = $state(false);
  let saved = $state(false);
  let error = $state('');
  let initializedDrafts = $state(false);

  $effect(() => {
    if (!loadingPayload && !initializedDrafts) {
      inputDraft = initialInput;
      expectedOutputDraft = initialExpectedOutput;
      initializedDrafts = true;
    }
  });

  $effect(() => {
    if (projectId && !selectedProjectId) {
      selectedProjectId = projectId;
    }
  });

  $effect(() => {
    let cancelled = false;
    loadingLists = true;
    error = '';
    const load = async () => {
      try {
        const [datasetRes, projectList] = await Promise.all([
          listEvalDatasets(projectId || undefined),
          !projectId && canCreateDataset ? listProjects().catch(() => []) : Promise.resolve([])
        ]);
        if (cancelled) return;
        datasets = datasetRes.items;
        projects = projectList;
        if (datasets.length > 0 && !selectedDatasetId) {
          selectedDatasetId = datasets[0].id;
        }
        if (!selectedProjectId && projectList.length > 0) {
          selectedProjectId = projectList[0].id;
        }
      } catch (cause) {
        if (!cancelled) {
          error = errorMessage(cause, 'Failed to load evaluation datasets.');
        }
      } finally {
        if (!cancelled) {
          loadingLists = false;
        }
      }
    };
    void load();
    return () => {
      cancelled = true;
    };
  });

  const datasetOptions = $derived(
    datasets.map((ds) => ({ value: ds.id, label: `${ds.name} (${ds.item_count} items)` }))
  );
  const projectOptions = $derived(projects.map((proj) => ({ value: proj.id, label: proj.name })));

  const isDirty = $derived(
    !saved &&
      (Boolean(newDatasetName.trim()) ||
        (initializedDrafts && (inputDraft !== initialInput || expectedOutputDraft !== initialExpectedOutput)))
  );

  async function handleSubmit(event: SubmitEvent, close: () => void) {
    event.preventDefault();
    if (saving || loadingPayload || payloadError) return;
    saving = true;
    error = '';
    try {
      let targetDatasetId = selectedDatasetId;
      if (!targetDatasetId && newDatasetName.trim()) {
        const owningProjectId = projectId || selectedProjectId;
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
      await createEvalDatasetItem(
        targetDatasetId,
        { input: inputDraft, variables: initialVariables, expected_output: expectedOutputDraft, metadata },
        crypto.randomUUID()
      );
      saved = true;
      saving = false;
      notify('Saved test case to evaluation dataset.');
      onSaved?.(targetDatasetId);
      await tick();
      close();
    } catch (cause) {
      error = errorMessage(cause, 'Failed to save test case to dataset.');
    } finally {
      saving = false;
    }
  }
</script>

<FormDialog {title} {description} busy={saving} dirty={isDirty} {onClose}>
  {#snippet children(close)}
    <form class="stack" onsubmit={(event) => void handleSubmit(event, close)} data-testid="save-to-dataset-dialog">
      {#if payloadError}
        <Callout tone="danger">{payloadError}</Callout>
      {/if}
      {#if error}
        <Callout tone="danger">{error}</Callout>
      {/if}

      {#if loadingPayload || loadingLists}
        <Skeleton label="Loading request payload and datasets…" rows={3} />
      {:else}
        <SelectField
          label="Target dataset"
          placeholder={canCreateDataset ? 'Create new dataset…' : 'Choose a dataset…'}
          options={datasetOptions}
          bind:value={selectedDatasetId}
        />

        {#if !selectedDatasetId && canCreateDataset}
          {#if !projectId && projectOptions.length > 0}
            <SelectField
              label="Project"
              placeholder="Choose a project…"
              options={projectOptions}
              bind:value={selectedProjectId}
            />
          {/if}
          <InputField label="New dataset name" bind:value={newDatasetName} />
        {/if}

        <TextareaField label="Test case input" rows={4} bind:value={inputDraft} />
        <TextareaField label="Expected output" rows={4} bind:value={expectedOutputDraft} />

        <div class="page-actions">
          <Button type="submit" variant="primary" busy={saving} disabled={saving || Boolean(payloadError)}>
            Save test case
          </Button>
          <Button variant="quiet" disabled={saving} onclick={close}>Cancel</Button>
        </div>
      {/if}
    </form>
  {/snippet}
</FormDialog>
