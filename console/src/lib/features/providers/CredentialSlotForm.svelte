<script lang="ts">
  import FormField from '#lib/components/FormField.svelte';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import type { SlotField } from './credentialSlotDraft';
  import ExternalReferenceEditor from './ExternalReferenceEditor.svelte';
  import type { CredentialSlot as Slot } from '#lib/domain/providers/api.js';

  let {
    slot = $bindable(),
    grant,
    canManage,
    secret = $bindable(),
    useExternal = $bindable(),
    externalValue = $bindable(),
    models = $bindable(),
    routes = $bindable(),
    keys = $bindable(),
    errors,
    busy,
    onSubmit,
    onCancel
  }: {
    slot: Slot;
    grant: boolean;
    canManage: boolean;
    secret: string;
    useExternal: boolean;
    externalValue: string;
    models: string;
    routes: string;
    keys: string;
    errors: FieldErrors<SlotField>;
    busy: boolean;
    onSubmit: (event: SubmitEvent) => void;
    onCancel: () => void;
  } = $props();
  const limits = [
    ['requests_per_minute', 'Requests / minute'],
    ['tokens_per_minute', 'Tokens / minute'],
    ['input_tokens_per_minute', 'Input tokens / minute'],
    ['output_tokens_per_minute', 'Output tokens / minute'],
    ['max_concurrency', 'Concurrent requests']
  ] as const;
</script>

<form onsubmit={onSubmit}>
  <fieldset disabled={!canManage || Boolean(busy)}>
    <legend class="sr-only">Credential settings</legend>
    <div class="form-grid">
      <FormField label="Name" error={errors.name}>
        {#snippet control(attributes)}
          <input {...attributes} required bind:value={slot.name} />
        {/snippet}
      </FormField>
      <FormField label="Priority" error={errors.priority}>
        {#snippet control(attributes)}
          <input
            {...attributes}
            type="number"
            min="0"
            max="65535"
            bind:value={slot.priority}
          />
        {/snippet}
      </FormField>
      <FormField label="Weight" error={errors.weight}>
        {#snippet control(attributes)}
          <input
            {...attributes}
            type="number"
            min="1"
            bind:value={slot.weight}
          />
        {/snippet}
      </FormField>
      {#if !grant}
        <label class="check-field">
          <input type="checkbox" bind:checked={useExternal} />Use an external
          credential version
        </label>
        {#if useExternal}<div class="form-field full">
            <ExternalReferenceEditor
              bind:value={externalValue}
              error={errors.reference}
            />
          </div>{:else}<FormField label="Credential" error={errors.credential}>
            {#snippet control(attributes)}
              <input
                {...attributes}
                type="password"
                autocomplete="new-password"
                bind:value={secret}
                placeholder="Leave blank to retain the stored secret"
              />
            {/snippet}
          </FormField>{/if}{/if}
      <FormField label="Allowed models" error={errors.models}>
        {#snippet control(attributes)}
          <textarea
            {...attributes}
            bind:value={models}
            placeholder="One upstream model ID per line, or blank for all models"
            rows="2"></textarea>
        {/snippet}
      </FormField>
      <FormField label="Allowed routes" error={errors.routes}>
        {#snippet control(attributes)}
          <input
            {...attributes}
            bind:value={routes}
            placeholder="All routes, or comma-separated route names"
          />
        {/snippet}
      </FormField>
      <FormField label="Allowed gateway keys" error={errors.keys}>
        {#snippet control(attributes)}
          <input
            {...attributes}
            bind:value={keys}
            placeholder="All keys, or comma-separated key IDs"
          />
        {/snippet}
      </FormField>
      {#each limits as [limit, label] (limit)}
        <FormField {label} error={undefined}>
          {#snippet control(attributes)}
            <input
              {...attributes}
              type="number"
              min="1"
              bind:value={slot[limit]}
            />
          {/snippet}
        </FormField>
      {/each}
      <label class="check-field">
        <input type="checkbox" bind:checked={slot.enabled} /> Enabled
      </label>
    </div>
    <div class="form-actions is-sticky">
      <button
        class="button button-primary"
        aria-busy={busy}
        disabled={Boolean(busy)}
      >
        Save credential
      </button>
      <button class="button button-secondary" type="button" onclick={onCancel}>
        Cancel
      </button>
    </div>
  </fieldset>
</form>

<style>
  fieldset {
    display: grid;
    min-width: 0;
    gap: var(--space);
    padding: 0;
  }
</style>
