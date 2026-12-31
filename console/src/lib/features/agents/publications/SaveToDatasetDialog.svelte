<script lang="ts">
  import { tick, untrack } from 'svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { getRequestPayload } from '#lib/features/usage/history/api.js';
  import { extractDatasetCaseFromPayload } from './payloadExtract.js';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { errorMessage } from '#lib/management/http.js';
  import DatasetTargetFields from './DatasetTargetFields.svelte';
  import { DatasetTarget } from './datasetTarget.svelte.js';
  import { createEvalDatasetItem } from './evalApi.js';

  let {
    title = 'Save to evaluation dataset',
    description = 'Dataset readers can see this test case and its source details after the captured payload expires.',
    projectId = '',
    requestId,
    initialVariables = {},
    metadata = {},
    onSaved,
    onClose
  }: {
    title?: string;
    description?: string;
    projectId?: string;
    requestId: string;
    initialVariables?: Record<string, unknown>;
    metadata?: Record<string, unknown>;
    onSaved?: (datasetId: string) => void;
    onClose: () => void;
  } = $props();

  let inputDraft = $state('');
  let expectedOutputDraft = $state('');
  let saving = $state(false);
  let saved = $state(false);
  let error = $state('');
  let initialInput = $state('');
  let initialExpectedOutput = $state('');
  let payloadReloadToken = $state(0);
  const payload = useAction();

  // Retained request content lives only inside this dialog. The action
  // cancels reads on close or principal changes without caching the payload.
  $effect(() => {
    const id = requestId;
    void payloadReloadToken;
    untrack(
      () =>
        void payload.run(
          (signal) => getRequestPayload(id, signal),
          (value) => {
            const extracted = extractDatasetCaseFromPayload(value);
            initialInput = inputDraft = extracted.input;
            initialExpectedOutput = expectedOutputDraft = extracted.expectedOutput;
          },
          { fallback: 'Could not load the captured payload for this request.' }
        )
    );
    return () => payload.cancel();
  });

  function retryPayload() {
    payloadReloadToken += 1;
  }

  const target = new DatasetTarget(
    'request',
    () => projectId,
    (message) => (error = message)
  );
  const canSubmit = $derived(!saving && !payload.busy && !target.loading && !payload.error && !target.loadError);
  const isDirty = $derived(
    !saved &&
      (Boolean(target.newDatasetName.trim()) ||
        inputDraft !== initialInput ||
        expectedOutputDraft !== initialExpectedOutput)
  );

  async function handleSubmit(event: SubmitEvent & { currentTarget: HTMLFormElement }, close: () => void) {
    event.preventDefault();
    if (!canSubmit) return;
    const form = event.currentTarget;
    error = '';
    if (!target.validate()) {
      await focusFormError(form);
      return;
    }
    saving = true;
    try {
      const targetDatasetId = target.selectedDatasetId || (await target.create());
      if (!targetDatasetId) return;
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

<FormDialog {title} {description} requiredLegend busy={saving} dirty={isDirty} {onClose}>
  {#snippet children(close)}
    <form
      class="stack"
      novalidate
      onsubmit={(event) => void handleSubmit(event, close)}
      data-testid="save-to-dataset-dialog"
    >
      {#if payload.error}
        <Callout tone="danger">
          {payload.error}
          {#snippet actions()}
            <Button small variant="secondary" srContext="loading request payload" onclick={retryPayload}>Retry</Button>
          {/snippet}
        </Callout>
      {/if}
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
      {#if error}
        <Callout tone="danger">{error}</Callout>
      {/if}

      {#if payload.busy || target.loading}
        <Skeleton label="Loading request payload and datasets…" rows={3} />
      {:else}
        <DatasetTargetFields {target} />

        <TextareaField label="Test case input" rows={4} bind:value={inputDraft} />
        <TextareaField label="Expected output" rows={4} bind:value={expectedOutputDraft} />

        <div class="page-actions">
          <Button type="submit" variant="primary" busy={saving} disabled={!canSubmit}>Save test case</Button>
          <Button variant="quiet" disabled={saving} onclick={close}>Cancel</Button>
        </div>
      {/if}
    </form>
  {/snippet}
</FormDialog>
