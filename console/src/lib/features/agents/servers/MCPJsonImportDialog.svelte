<script lang="ts">
  import { useQueryClient } from '@tanstack/svelte-query';
  import Callout from '#lib/components/Callout.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useMutationIntents } from '#lib/editing/mutationIntent.svelte.js';
  import { errorMessage } from '#lib/management/http.js';
  import { agentKeys } from '#lib/features/agents/queries.js';
  import { createServer } from './serverApi.js';
  import {
    buildImportCreateRequest,
    parseMcpJson,
    type ImportableRemoteEntry,
    type InvalidImportEntry,
    type UnsupportedStdioEntry
  } from './mcpJsonImport.js';

  let { projects, onClose }: { projects: { id: string; name: string }[]; onClose: () => void } = $props();

  const client = useQueryClient();
  const intents = useMutationIntents();

  let projectId = $state('');
  let rawJson = $state('');
  let fileName = $state('');
  let parseError = $state('');
  let formError = $state('');
  let remoteEntries = $state<ImportableRemoteEntry[]>([]);
  let stdioEntries = $state<UnsupportedStdioEntry[]>([]);
  let invalidEntries = $state<InvalidImportEntry[]>([]);
  let submitting = $state(false);
  let submitSummary = $state<{ imported: number; failed: number } | null>(null);

  const selectedPending = $derived(remoteEntries.filter((entry) => entry.selected && entry.status !== 'imported'));
  const hasUnsavedWork = $derived(
    (rawJson.trim().length > 0 || remoteEntries.length > 0) &&
      !(submitSummary !== null && submitSummary.failed === 0 && selectedPending.length === 0)
  );

  function applyJson(text: string) {
    rawJson = text;
    formError = '';
    submitSummary = null;
    if (!text.trim()) {
      parseError = '';
      remoteEntries = [];
      stdioEntries = [];
      invalidEntries = [];
      return;
    }
    const parsed = parseMcpJson(text);
    if (!parsed.ok) {
      parseError = parsed.error;
      remoteEntries = [];
      stdioEntries = [];
      invalidEntries = [];
      return;
    }
    // The document may hold header and env secrets; do not keep it on screen.
    rawJson = '';
    parseError = '';
    remoteEntries = parsed.remote;
    stdioEntries = parsed.stdio;
    invalidEntries = parsed.invalid;
  }

  async function handleFileChange(event: Event & { currentTarget: HTMLInputElement }) {
    const file = event.currentTarget.files?.[0];
    if (!file) return;
    if (file.size > 1024 * 1024) {
      parseError = 'Choose an mcp.json file no larger than 1 MiB.';
      return;
    }
    fileName = file.name;
    const text = await file.text();
    applyJson(text);
  }

  async function submitImport(event: SubmitEvent) {
    event.preventDefault();
    if (submitting) return;
    formError = '';

    if (!projectId) {
      formError = 'Choose a target project before importing servers.';
      return;
    }

    const targets = remoteEntries.filter((entry) => entry.selected && entry.status !== 'imported');
    if (targets.length === 0) {
      formError = 'Select at least one remote MCP server to import.';
      return;
    }

    for (const entry of targets) {
      if (!entry.name.trim()) {
        formError = 'Every selected server must have a name.';
        return;
      }
      if (!URL.canParse(entry.endpoint.trim())) {
        formError = `Enter a valid URL for ${entry.name}.`;
        return;
      }
    }

    submitting = true;
    let importedCount = 0;
    let failedCount = 0;

    try {
      for (const entry of targets) {
        entry.error = '';
        try {
          const created = await intents.submit(entry.id, buildImportCreateRequest(entry, projectId), createServer);
          client.setQueryData(agentKeys.server(created.id), created);
          entry.status = 'imported';
          entry.credential = '';
          importedCount += 1;
        } catch (err) {
          entry.status = 'failed';
          entry.error = errorMessage(err, 'Unable to register server.');
          failedCount += 1;
        }
      }

      if (importedCount > 0) {
        await client.invalidateQueries({ queryKey: agentKeys.servers() });
      }

      submitSummary = { imported: importedCount, failed: failedCount };

      if (failedCount === 0 && importedCount > 0) {
        notify(
          importedCount === 1
            ? 'Imported 1 MCP server. Preview and approve its tool catalog to expose tools.'
            : `Imported ${importedCount} MCP servers. Preview and approve each tool catalog to expose tools.`
        );
        onClose();
      }
    } finally {
      submitting = false;
    }
  }
</script>

<FormDialog
  title="Import mcp.json"
  description="Upload or paste an mcp.json configuration from Cursor, Claude Desktop, or VS Code to register remote HTTP servers."
  placement="side"
  size="wide"
  busy={submitting}
  dirty={hasUnsavedWork}
  {onClose}
>
  {#snippet children(close)}
    <form class="import-form" novalidate onsubmit={submitImport}>
      <fieldset disabled={submitting} class="import-fieldset">
        <legend class="sr-only">Import configuration</legend>

        <SelectField
          label="Project"
          required
          placeholder="Choose project"
          options={projects.map((item) => ({ value: item.id, label: item.name }))}
          bind:value={projectId}
        />

        <FormField
          label="mcp.json file"
          hint={fileName ? `Loaded ${fileName}` : 'Upload a local mcp.json file or paste its JSON below.'}
        >
          {#snippet control(attrs)}
            <input {...attrs} type="file" accept=".json,application/json" onchange={handleFileChange} />
          {/snippet}
        </FormField>

        <TextareaField
          label="mcp.json contents"
          rows={7}
          placeholder={`{\n  "mcpServers": {\n    "github": { "url": "https://api.githubcopilot.com/mcp/" }\n  }\n}`}
          bind:value={rawJson}
          oninput={(event) => applyJson(event.currentTarget.value)}
        />
      </fieldset>

      <FormErrorSummary message={parseError || formError} />

      {#if submitSummary && submitSummary.failed > 0}
        <Callout tone="warning" title="Partial import completed">
          <p>
            Imported {submitSummary.imported}
            {submitSummary.imported === 1 ? 'server' : 'servers'}. {submitSummary.failed}
            {submitSummary.failed === 1 ? 'server failed' : 'servers failed'} — review errors below and retry.
          </p>
        </Callout>
      {/if}

      {#if remoteEntries.length > 0}
        <section class="preview-section" aria-labelledby="import-remote-heading">
          <div class="section-header">
            <h3 id="import-remote-heading">Remote HTTP servers ({remoteEntries.length})</h3>
            <span class="section-hint">Servers start with an empty tool catalog until previewed and approved.</span>
          </div>

          <div class="entry-list">
            {#each remoteEntries as entry (entry.id)}
              <div class="entry-card">
                <div class="entry-top">
                  <CheckField
                    label={entry.name || 'Unnamed server'}
                    checked={entry.selected}
                    disabled={submitting || entry.status === 'imported'}
                    onchange={(event) => {
                      entry.selected = event.currentTarget.checked;
                    }}
                  />
                  <div class="entry-badges">
                    <StatusBadge label="Streamable HTTP" />
                    {#if entry.status === 'imported'}
                      <StatusBadge tone="success" label="Imported" />
                    {:else if entry.status === 'failed'}
                      <StatusBadge tone="danger" label="Failed" />
                    {:else}
                      <StatusBadge label="Ready" />
                    {/if}
                  </div>
                </div>

                {#if entry.selected && entry.status !== 'imported'}
                  <div class="entry-fields">
                    <InputField label="Name" required maxlength={100} disabled={submitting} bind:value={entry.name} />
                    <InputField
                      label="Endpoint"
                      type="url"
                      required
                      disabled={submitting}
                      bind:value={entry.endpoint}
                    />
                    <InputField
                      label="Bearer credential"
                      type="password"
                      autocomplete="new-password"
                      disabled={submitting}
                      hint={entry.hadAuthorizationHeader
                        ? 'Authorization header token was stripped for security. Enter a bearer token if required.'
                        : 'Optional bearer token sent to this MCP endpoint.'}
                      bind:value={entry.credential}
                    />
                  </div>
                  {#if entry.strippedHeaderNames.length > 0}
                    <p class="entry-note">
                      Custom headers omitted: {entry.strippedHeaderNames.join(', ')}. Configure OAuth or bearer
                      credentials after import if required.
                    </p>
                  {/if}
                {/if}

                {#if entry.error}
                  <p class="entry-error" role="alert">{entry.error}</p>
                {/if}
              </div>
            {/each}
          </div>
        </section>
      {/if}

      {#if stdioEntries.length > 0}
        <Callout tone="warning" title={`Local stdio servers skipped (${stdioEntries.length})`}>
          <p>
            Local stdio servers cannot be imported directly because OLP requires an approved executable and SHA256
            digest. Register them individually using New server:
          </p>
          <ul class="skipped-list">
            {#each stdioEntries as entry (entry.id)}
              <li><strong>{entry.name}</strong> (<code>{entry.command}</code>)</li>
            {/each}
          </ul>
        </Callout>
      {/if}

      {#if invalidEntries.length > 0}
        <Callout tone="danger" title={`Invalid entries skipped (${invalidEntries.length})`}>
          <ul class="skipped-list">
            {#each invalidEntries as entry (entry.id)}
              <li><strong>{entry.name}</strong>: {entry.reason}</li>
            {/each}
          </ul>
        </Callout>
      {/if}

      <FormActions
        submit={selectedPending.length > 0
          ? `Import ${selectedPending.length} ${selectedPending.length === 1 ? 'server' : 'servers'}`
          : 'Import servers'}
        busyLabel="Importing…"
        busy={submitting}
        disabled={selectedPending.length === 0}
        onCancel={close}
        sticky
      />
    </form>
  {/snippet}
</FormDialog>

<style>
  .import-form {
    display: flex;
    flex-direction: column;
    gap: 1.25rem;
  }

  .import-fieldset {
    display: flex;
    flex-direction: column;
    gap: 1rem;
    margin: 0;
    padding: 0;
    border: 0;
  }

  .preview-section {
    display: flex;
    flex-direction: column;
    gap: 0.75rem;
  }

  .section-header {
    display: flex;
    flex-direction: column;
    gap: 0.125rem;
  }

  .section-header h3 {
    margin: 0;
    font-size: var(--text-body);
    font-weight: 600;
  }

  .section-hint {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }

  .entry-list {
    display: flex;
    flex-direction: column;
    gap: 0.75rem;
  }

  .entry-card {
    display: flex;
    flex-direction: column;
    gap: 0.75rem;
    padding: 0.875rem 1rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
    background: var(--surface);
  }

  .entry-top {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
  }

  .entry-badges {
    display: flex;
    flex-wrap: wrap;
    gap: 0.375rem;
  }

  .entry-fields {
    display: grid;
    grid-template-columns: 1fr;
    gap: 0.75rem;
    padding-top: 0.5rem;
    border-top: 1px solid var(--border-hairline);
  }

  .entry-note {
    margin: 0;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }

  .entry-error {
    margin: 0;
    color: var(--danger);
    font-size: var(--text-control-sm);
  }

  .skipped-list {
    margin: 0.375rem 0 0;
    padding-left: 1.25rem;
  }
</style>
