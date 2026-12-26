<script lang="ts">
  import CheckField from '#lib/components/CheckField.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import FormRequiredLegend from '#lib/components/FormRequiredLegend.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import { apiKeyOptions, routeSlugOptions } from '#lib/domain/options.js';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import type { SlotField } from './credentialSlotDraft.js';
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
  <fieldset class="stack" disabled={!canManage || Boolean(busy)}>
    <legend class="sr-only">Credential settings</legend>
    <FormRequiredLegend />
    <div class="form-grid">
      <InputField label="Name" error={errors.name} required bind:value={slot.name} />
      <InputField
        label="Priority"
        error={errors.priority}
        type="number"
        min="0"
        max="65535"
        bind:value={slot.priority}
      />
      <InputField label="Weight" error={errors.weight} type="number" min="1" bind:value={slot.weight} />
      {#if !grant}
        <CheckField label="Use an external credential version" bind:checked={useExternal} />
        {#if useExternal}<div class="form-field full">
            <ExternalReferenceEditor bind:value={externalValue} error={errors.reference} />
          </div>{:else}<InputField
            label="Credential"
            error={errors.credential}
            type="password"
            autocomplete="new-password"
            bind:value={secret}
            placeholder="Leave blank to retain the stored secret"
          />{/if}{/if}
      <TextareaField
        label="Allowed models"
        error={errors.models}
        bind:value={models}
        placeholder="One upstream model ID per line, or blank for all models"
        rows={2}
      />
      <FormField label="Allowed routes" error={errors.routes}>
        {#snippet control(attributes)}
          <EntityPicker
            {...attributes}
            multiple
            source={routeSlugOptions}
            emptyLabel="All routes"
            disabled={!canManage || Boolean(busy)}
            bind:value={routes}
          />
        {/snippet}
      </FormField>
      <FormField label="Allowed gateway keys" error={errors.keys}>
        {#snippet control(attributes)}
          <EntityPicker
            {...attributes}
            multiple
            source={apiKeyOptions}
            emptyLabel="All API keys"
            disabled={!canManage || Boolean(busy)}
            bind:value={keys}
          />
        {/snippet}
      </FormField>
      {#each limits as [limit, label] (limit)}
        <InputField {label} type="number" min="1" bind:value={slot[limit]} />
      {/each}
      <CheckField label="Enabled" bind:checked={slot.enabled} />
    </div>
    <FormActions sticky submit="Save credential" {busy} {onCancel} />
  </fieldset>
</form>
