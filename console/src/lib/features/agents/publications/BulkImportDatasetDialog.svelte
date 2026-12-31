<script lang="ts">
  import { tick } from 'svelte';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { formatBytes } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import { importEvalDatasetItems, type EvalDatasetBulkImportResponse } from './evalApi.js';

  type ImportFormat = 'jsonl' | 'csv';

  type AttachedFile = { name: string; size: number; content: string };

  const DATASET_MAX_ITEMS = 500;
  const MAX_PAYLOAD_BYTES = 16 * 1024 * 1024;

  let {
    datasetId,
    datasetName,
    itemCount = 0,
    onImported,
    onClose
  }: {
    datasetId: string;
    datasetName: string;
    itemCount?: number;
    onImported: (result: EvalDatasetBulkImportResponse) => void;
    onClose: () => void;
  } = $props();

  let format = $state<ImportFormat>('jsonl');
  let pastedContent = $state('');
  let attachedFile = $state<AttachedFile | null>(null);
  let fileInput = $state<HTMLInputElement | null>(null);
  let reading = $state(false);
  let importing = $state(false);
  let imported = $state(false);
  let error = $state('');

  const formatOptions = [
    { value: 'jsonl' as ImportFormat, label: 'JSONL (one JSON object per line)' },
    { value: 'csv' as ImportFormat, label: 'CSV (table with header row)' }
  ];

  const formatHint =
    'Supports input, expected_output, variables, and metadata fields. Common JSON record and chat-message shapes are detected automatically. A .json file also needs one object per line; arrays are not supported.';

  function estimateRowCount(text: string, importFormat: ImportFormat): number {
    const cleaned = text.replace(/^\uFEFF/, '');
    if (!cleaned.trim()) return 0;
    if (importFormat === 'jsonl') {
      let count = 0;
      for (const line of cleaned.split(/\r?\n/)) {
        if (line.trim().length > 0) count += 1;
      }
      return count;
    }
    // Count non-empty CSV records respecting quoted newlines, then subtract the header row.
    let records = 0;
    let inQuotes = false;
    let hasContent = false;
    for (let i = 0; i < cleaned.length; i += 1) {
      const ch = cleaned[i];
      if (ch === '"') {
        if (inQuotes && cleaned[i + 1] === '"') {
          i += 1;
        } else {
          inQuotes = !inQuotes;
        }
        hasContent = true;
      } else if (!inQuotes && (ch === '\n' || ch === '\r')) {
        if (ch === '\r' && cleaned[i + 1] === '\n') i += 1;
        if (hasContent) {
          records += 1;
          hasContent = false;
        }
      } else if (!/\s/.test(ch)) {
        hasContent = true;
      }
    }
    if (hasContent) records += 1;
    return Math.max(0, records - 1);
  }

  const activeContent = $derived(attachedFile ? attachedFile.content : pastedContent);
  const remainingCapacity = $derived(Math.max(0, DATASET_MAX_ITEMS - itemCount));
  const estimatedRows = $derived(estimateRowCount(activeContent, format));
  const exceedsCapacity = $derived(estimatedRows > remainingCapacity);
  const isDirty = $derived(!imported && Boolean(attachedFile || pastedContent.trim()));

  async function clearFile() {
    attachedFile = null;
    error = '';
    if (fileInput) {
      fileInput.value = '';
    }
    await tick();
    fileInput?.focus();
  }

  async function handleFileChange(event: Event) {
    const input = event.currentTarget as HTMLInputElement;
    const file = input.files?.[0];
    if (!file) return;
    error = '';
    attachedFile = null;
    if (file.size > MAX_PAYLOAD_BYTES) {
      error = 'Choose a file smaller than 16 MiB.';
      input.value = '';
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
      const text = await file.text();
      attachedFile = { name: file.name, size: file.size, content: text };
    } catch (cause) {
      error = errorMessage(cause, 'Could not read the selected file.');
      input.value = '';
    } finally {
      reading = false;
    }
  }

  async function handleSubmit(event: SubmitEvent, close: () => void) {
    event.preventDefault();
    if (importing || reading || !activeContent.trim()) return;
    if (new Blob([JSON.stringify({ format, content: activeContent })]).size > MAX_PAYLOAD_BYTES) {
      error = 'The encoded upload exceeds 16 MiB. Split it into smaller files.';
      return;
    }
    importing = true;
    error = '';
    try {
      const result = await importEvalDatasetItems(datasetId, { format, content: activeContent }, crypto.randomUUID());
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
  description={`Bulk import up to ${DATASET_MAX_ITEMS} test cases into "${datasetName}" from a JSONL, JSON, or CSV file.`}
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
        <label class="field-label" for="dataset-import-file">Upload JSONL, JSON, or CSV file</label>
        <input
          id="dataset-import-file"
          bind:this={fileInput}
          type="file"
          accept=".jsonl,.ndjson,.json,.csv,application/x-ndjson,application/json,text/csv"
          disabled={importing || reading}
          onchange={(event) => void handleFileChange(event)}
        />
      </div>

      <SelectField
        label="Format"
        hint={formatHint}
        options={formatOptions}
        bind:value={format}
        disabled={importing || reading}
      />

      {#if exceedsCapacity}
        <Callout tone="warning">
          {`Estimated ${estimatedRows} test case${estimatedRows === 1 ? '' : 's'} exceed${estimatedRows === 1 ? 's' : ''} the remaining capacity of ${remainingCapacity} (${itemCount} of ${DATASET_MAX_ITEMS} items used).`}
        </Callout>
      {/if}

      {#if attachedFile}
        <div class="file-summary" data-testid="bulk-import-file-summary">
          <div class="file-summary-details">
            <strong class="file-name">{attachedFile.name}</strong>
            <div class="file-meta">
              <span>{formatBytes(attachedFile.size)}</span>
              <span>·</span>
              <span>~{estimatedRows} test case{estimatedRows === 1 ? '' : 's'}</span>
              <span>·</span>
              <span>Remaining capacity: {remainingCapacity} of {DATASET_MAX_ITEMS} items</span>
            </div>
          </div>
          <div class="file-summary-actions">
            <Button
              variant="quiet"
              small
              busy={reading}
              disabled={importing || reading}
              onclick={() => void clearFile()}
            >
              Clear file
            </Button>
          </div>
        </div>
      {:else}
        <TextareaField
          label="Payload content"
          hint={`Remaining capacity: ${remainingCapacity} of ${DATASET_MAX_ITEMS} items.`}
          rows={6}
          class="mono"
          spellcheck="false"
          placeholder={format === 'csv'
            ? 'input,expected_output,variables,metadata\n"Hello","Hi there","{}","{}"'
            : '{"input":"Hello","expected_output":"Hi there","variables":{}}'}
          bind:value={pastedContent}
          disabled={importing || reading}
        />
      {/if}

      <div class="page-actions">
        <Button
          type="submit"
          variant="primary"
          busy={importing}
          disabled={importing || reading || !activeContent.trim()}
        >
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
  .file-summary {
    display: flex;
    align-items: flex-start;
    justify-content: space-between;
    gap: var(--space-tight);
    padding: var(--space-tight);
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface-subtle);
  }
  .file-summary-details {
    display: grid;
    gap: 0.25rem;
    min-width: 0;
  }
  .file-summary-actions {
    flex-shrink: 0;
    white-space: nowrap;
  }
  .file-name {
    font-size: var(--text-body-sm);
    overflow-wrap: anywhere;
  }
  .file-meta {
    display: flex;
    flex-wrap: wrap;
    gap: 0.35rem;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
</style>
