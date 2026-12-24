<script lang="ts">
  import CheckField from '#lib/components/CheckField.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import JsonField from '#lib/components/JsonField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import { apiKeyOptions, projectOptions, routeSlugOptions } from '#lib/domain/options.js';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import type { RetrievalBindingForm } from './lifecycle';
  import { retrievalBackendLabels, type RetrievalBindingField } from './retrievalBindingDraft';

  let {
    draft = $bindable(),
    errors,
    existing
  }: { draft: RetrievalBindingForm; errors: FieldErrors<RetrievalBindingField>; existing: boolean } = $props();
</script>

<div class="form-grid">
  <InputField label="Name" error={errors.name} bind:value={draft.name} required maxlength={100} />
  <FormField label="Owning project ID" error={errors.project}>
    {#snippet control(attributes)}
      <EntityPicker
        {...attributes}
        source={projectOptions}
        emptyLabel="Choose a project"
        bind:value={draft.project}
        required
        readonly={existing}
      />
    {/snippet}
  </FormField>
  <FormField label="Route">
    {#snippet control(attributes)}
      <EntityPicker
        {...attributes}
        source={routeSlugOptions}
        emptyLabel="Choose a route"
        bind:value={draft.route}
        required
      />
    {/snippet}
  </FormField>
  <InputField label="Target ID" error={errors.target} class="mono" bind:value={draft.target} required />
  <SelectField label="Backend" options={retrievalBackendLabels} bind:value={draft.backend} />
  <InputField label="Backend resource" error={errors.resource} class="mono" bind:value={draft.resource} required />
</div>
<p class="section-help">Native Knowledge Base ID, RAG corpus name, or search index.</p>
<JsonField
  label="Field mappings (JSON)"
  rootType="object"
  error={errors.fields}
  template={'{\n  "text": "content",\n  "id": "id",\n  "metadata": {}\n}'}
  bind:value={draft.fields}
  rows={5}
/>
<p class="section-help">Map filter keys under metadata. Azure requires text and id.</p>
<FormField label="API-key grants (UUIDs, one per line)" error={errors.grants} full>
  {#snippet control(attributes)}
    <EntityPicker
      {...attributes}
      multiple
      delimiter="newline"
      source={apiKeyOptions}
      emptyLabel="Choose API keys"
      bind:value={draft.grants}
    />
  {/snippet}
</FormField>
<p class="section-help">Active project keys only; empty grants no access.</p>
<CheckField label="Enable queries" bind:checked={draft.enabled} />
