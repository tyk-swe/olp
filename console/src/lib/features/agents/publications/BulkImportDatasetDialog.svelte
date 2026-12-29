<script lang="ts">
  import { tick } from 'svelte';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { errorMessage } from '#lib/management/http.js';
  import { importEvalDatasetItems, type EvalDatasetBulkImportResponse } from './evalApi.js';

  type ImportFormat = 'jsonl' | 'csv';

  let {
    datasetId,
    datasetName,
    onImported,
    onClose
  }: {
    datasetId: string;
    datasetName: string;
    onImported: (result: EvalDatasetBulkImportResponse) => void;
    onClose: () => void;
  } = $props();

  let format = $state<ImportFormat>('jsonl');
  let content = $state('');
  let fileName = $state('');
  let reading = $state(false);
  let importing = $state(false);
  let imported = $state(false);
  let error = $state('');

  const formatOptions = [
    { value: 'jsonl' as ImportFormat, label: 'JSONL (native, eval_record, or openai_messages)' },
    { value: 'csv' as ImportFormat, label: 'CSV (input, expected_output, variables, metadata)' }
  ];

  const isDirty = $derived(!imported && Boolean(content.trim()));

  async function handleFileChange(event: Event) {
    const input = event.currentTarget as HTMLInputElement;
    const file = input.files?.[0];
    if (!file) return;
    error = '';
    content = '';
    fileName = file.name;
    if (file.size > 16 * 1024 * 1024) {
      error = 'Choose a file smaller than 16 MiB.';
      return;
    }
    reading = true;
    const lower = file.name.toLowerCase();
    if (lower.endsWith('.csv')) {
      format = 'csv';
    } else if (lower.endsWith('.jsonl') || lower.endsWith('.ndjson') || lower.endsWith('.json')) {
      format = 'jsonl';
    }
    try {
      content = await file.text();
    } catch (cause) {
      error = errorMessage(cause, 'Could not read the selected file.');
    } finally {
      reading = false;
    }
  }

  async function handleSubmit(event: SubmitEvent, close: () => void) {
    event.preventDefault();
    if (importing || reading || !content.trim()) return;
    if (new Blob([JSON.stringify({ format, content })]).size > 16 * 1024 * 1024) {
      error = 'The encoded upload exceeds 16 MiB. Split it into smaller files.';
      return;
    }
    importing = true;
    error = '';
    try {
      const result = await importEvalDatasetItems(datasetId, { format, content }, crypto.randomUUID());
      imported = true;
      importing = false;
      notify(
        `Imported ${result.created_count} test case${result.created_count === 1 ? '' : 's'} into "${datasetName}".`
      );
      onImported(result);
      await tick();
      close();
    } catch (cause) {
      error = errorMessage(cause, 'Failed to import dataset items.');
    } finally {
      importing = false;
    }
  }
</script>

<FormDialog
  title="Import dataset items"
  description={`Bulk import up to 500 test cases into "${datasetName}" from a JSONL or CSV file.`}
  busy={importing}
  dirty={isDirty}
  {onClose}
>
  {#snippet children(close)}
    <form class="stack" onsubmit={(event) => void handleSubmit(event, close)} data-testid="bulk-import-dataset-dialog">
      {#if error}
        <Callout tone="danger">{error}</Callout>
      {/if}

      <div class="field">
        <label class="field-label" for="dataset-import-file">Upload CSV or JSONL file</label>
        <input
          id="dataset-import-file"
          type="file"
          accept=".jsonl,.ndjson,.csv,application/x-ndjson,text/csv"
          disabled={importing || reading}
          onchange={(event) => void handleFileChange(event)}
        />
        {#if fileName}
          <small class="muted">Selected: {fileName}</small>
        {/if}
      </div>

      <SelectField label="Format" options={formatOptions} bind:value={format} disabled={importing || reading} />

      <TextareaField
        label="Payload content"
        rows={6}
        class="mono"
        spellcheck="false"
        placeholder={format === 'csv'
          ? 'input,expected_output,variables,metadata\n"Hello","Hi there","{}","{}"'
          : '{"input":"Hello","expected_output":"Hi there","variables":{}}'}
        bind:value={content}
        disabled={importing || reading}
      />

      <div class="page-actions">
        <Button type="submit" variant="primary" busy={importing} disabled={importing || reading || !content.trim()}>
          Import items
        </Button>
        <Button variant="quiet" disabled={importing || reading} onclick={close}>Cancel</Button>
      </div>
    </form>
  {/snippet}
</FormDialog>

<style>
  .field {
    display: grid;
    gap: 0.35rem;
  }
  .field-label {
    font-weight: 500;
    font-size: var(--text-control-sm);
  }
</style>
