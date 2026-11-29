<script lang="ts">
  import ProviderProfileEditor from './ProviderProfileEditor.svelte';
  import ProviderCommitmentEditor from './ProviderCommitmentEditor.svelte';
  import ProviderConnectionFields from './ProviderConnectionFields.svelte';
  import PluginProfileField from './PluginProfileField.svelte';
  import type {
    Provider,
    ProviderKindCapability
  } from '#lib/domain/providers/api.js';
  import ProviderActivationControls from '#lib/features/providers/ProviderActivationControls.svelte';
  import {
    providerStatus,
    providerStatusTone
  } from '#lib/features/providers/providerReadiness.js';

  import type { ProviderEditor } from './providerEditor.svelte';
  let {
    current,
    providerSpec,
    editor
  }: {
    current: Provider;
    providerSpec: ProviderKindCapability | undefined;
    editor: ProviderEditor;
  } = $props();
  const editorView = $derived(editor.view);
  const editValues = $derived(editorView.draft);
  const busy = $derived(editorView.busy);
  const canManage = $derived(editor.canManage);
</script>

<section class="card editor" aria-labelledby="configuration-heading">
  <div class="heading">
    <h2 id="configuration-heading">Configuration</h2>
    <span class="badge {providerStatusTone(current)}">
      {providerStatus(current)}
    </span>
  </div>
  <p class="muted">
    Renaming keeps probe evidence and certification. Changing the endpoint,
    region, project, deployment, or API version clears the probe and resets
    capabilities to declared.
  </p>
  <div class="form-grid">
    {#if providerSpec && editValues}
      <ProviderConnectionFields
        values={editValues}
        spec={providerSpec}
        idPrefix="detail"
        disabled={!canManage}
        onChange={editor.touch}
      />
      <ProviderCommitmentEditor
        values={editValues}
        idPrefix="detail"
        disabled={!canManage}
        onChange={editor.touch}
      />
    {/if}
    {#if current.configuration.kind === 'plugin' && editValues}<PluginProfileField
        values={editValues}
        idPrefix="detail"
        disabled={!canManage || Boolean(busy) || current.state === 'disabled'}
        issues={editorView.validationIssues}
        onChange={editor.touch}
      />{/if}
  </div>
  {#if editValues}
    <ProviderProfileEditor
      values={editValues}
      idPrefix="detail"
      {editor}
      disabled={!canManage || Boolean(busy) || current.state === 'disabled'}
      onChange={editor.touch}
    />
  {/if}
  <ProviderActivationControls
    {current}
    {editor}
    canSave={Boolean(providerSpec && editValues && !editValues.document.issue)}
  />
</section>

<style>
  .editor {
    padding: var(--pad-card);
  }

  .heading {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-tight) var(--space);
    margin-bottom: 0.375rem;
  }

  .muted {
    margin-bottom: var(--space);
  }
</style>
