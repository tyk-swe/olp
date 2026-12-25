<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import ProviderProfileEditor from './ProviderProfileEditor.svelte';
  import ProviderConnectionFields from './ProviderConnectionFields.svelte';
  import ProviderHealthPolicyEditor from './ProviderHealthPolicyEditor.svelte';
  import PluginProfileField from './PluginProfileField.svelte';
  import type { Provider, ProviderKindCapability } from '#lib/domain/providers/api.js';
  import ProviderActivationControls from '#lib/features/providers/ProviderActivationControls.svelte';
  import { providerStatus, providerStatusTone } from '#lib/features/providers/providerReadiness.js';

  import type { ProviderEditor } from '#lib/features/providers/providerEditor.svelte.js';
  let {
    current,
    providerSpec,
    editor
  }: { current: Provider; providerSpec: ProviderKindCapability | undefined; editor: ProviderEditor } = $props();
  const editorView = $derived(editor.view);
  const editValues = $derived(editorView.draft);
  const busy = $derived(editorView.busy);
  const canManage = $derived(editor.canManage);
</script>

<section class="card editor" aria-labelledby="configuration-heading">
  <div class="heading">
    <h2 id="configuration-heading">Configuration</h2>
    <StatusBadge tone={providerStatusTone(current)} label={providerStatus(current)} />
  </div>
  <fieldset class="stack" disabled={Boolean(busy) || !canManage}>
    <div class="form-grid">
      {#if providerSpec && editValues}
        <ProviderConnectionFields
          values={editValues}
          spec={providerSpec}
          errors={editorView.fieldErrors}
          disabled={!canManage}
          onChange={editor.touch}
        />
      {/if}
      {#if current.configuration.kind === 'plugin' && editValues}<PluginProfileField
          values={editValues}
          idPrefix="detail"
          error={editorView.fieldErrors.profileId}
          disabled={!canManage || Boolean(busy)}
          issues={editorView.validationIssues}
          onChange={editor.touch}
        />{/if}
    </div>
    {#if editValues}
      <Advanced
        label="Advanced settings"
        defer
        open={Boolean(
          editorView.fieldErrors.authMode ||
          editorView.fieldErrors.profileId ||
          editorView.fieldErrors.apiVersion ||
          editorView.fieldErrors.deployment ||
          editorView.fieldErrors.healthFailureThreshold ||
          editorView.fieldErrors.healthFailureWindowSeconds ||
          editorView.fieldErrors.healthCircuitOpenSeconds ||
          editorView.fieldErrors.healthRateLimitCooldownSeconds ||
          editorView.fieldErrors.healthMaxCooldownSeconds ||
          editorView.fieldErrors.healthCredentialCooldownSeconds
        )}
      >
        <div class="form-grid">
          {#if providerSpec}<ProviderConnectionFields
              advanced
              values={editValues}
              spec={providerSpec}
              errors={editorView.fieldErrors}
              disabled={!canManage}
              onChange={editor.touch}
            />{/if}
        </div>
        <ProviderHealthPolicyEditor
          values={editValues}
          idPrefix="detail"
          errors={editorView.fieldErrors}
          disabled={!canManage || Boolean(busy)}
          onChange={editor.touch}
        />
        <ProviderProfileEditor
          values={editValues}
          idPrefix="detail"
          error={editorView.fieldErrors.profileId}
          {editor}
          disabled={!canManage || Boolean(busy)}
          onChange={editor.touch}
        />
      </Advanced>
    {/if}
  </fieldset>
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
</style>
