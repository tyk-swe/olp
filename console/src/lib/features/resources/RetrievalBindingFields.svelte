<script lang="ts">
  import FormField from '#lib/components/FormField.svelte';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import type { RetrievalBindingForm } from './lifecycle';
  import {
    retrievalBackendLabels,
    type RetrievalBindingField
  } from './retrievalBindingDraft';

  let {
    draft = $bindable(),
    errors,
    existing
  }: {
    draft: RetrievalBindingForm;
    errors: FieldErrors<RetrievalBindingField>;
    existing: boolean;
  } = $props();
</script>

<div class="form-grid">
  <FormField label="Name" error={errors.name}>
    {#snippet control(attributes)}
      <input {...attributes} bind:value={draft.name} required maxlength="100" />
    {/snippet}
  </FormField>
  <FormField label="Owning project ID" error={errors.project}>
    {#snippet control(attributes)}
      <input
        {...attributes}
        class="mono"
        bind:value={draft.project}
        required
        readonly={existing}
      />
    {/snippet}
  </FormField>
  <FormField label="Route" error={undefined}>
    {#snippet control(attributes)}
      <input {...attributes} bind:value={draft.route} required />
    {/snippet}
  </FormField>
  <FormField label="Target ID" error={errors.target}>
    {#snippet control(attributes)}
      <input {...attributes} class="mono" bind:value={draft.target} required />
    {/snippet}
  </FormField>
  <FormField label="Backend" error={undefined}>
    {#snippet control(attributes)}
      <select {...attributes} bind:value={draft.backend}>
        {#each Object.entries(retrievalBackendLabels) as [value, label] (value)}
          <option {value}>{label}</option>
        {/each}
      </select>
    {/snippet}
  </FormField>
  <FormField label="Backend resource" error={errors.resource}>
    {#snippet control(attributes)}
      <input
        {...attributes}
        class="mono"
        bind:value={draft.resource}
        required
      />
    {/snippet}
  </FormField>
</div>
<p class="section-help">
  Use the native Knowledge Base ID, full RAG corpus name or search index name
  configured as the route target's model.
</p>
<FormField label="Field mappings (JSON)" error={errors.fields}>
  {#snippet control(attributes)}
    <textarea
      {...attributes}
      class="mono"
      bind:value={draft.fields}
      rows="5"
      spellcheck="false"></textarea>
  {/snippet}
</FormField>
<p class="section-help">
  Map logical filter keys under metadata. Azure also requires text and id
  fields; title, url and search fields are optional.
</p>
<FormField label="API-key grants (UUIDs, one per line)" error={errors.grants}>
  {#snippet control(attributes)}
    <textarea
      {...attributes}
      class="mono"
      bind:value={draft.grants}
      rows="3"
      spellcheck="false"></textarea>
  {/snippet}
</FormField>
<p class="section-help">
  Only active keys in the owning project can receive access. An empty list
  grants no access.
</p>
<label class="check-field">
  <input type="checkbox" bind:checked={draft.enabled} />Enable queries
</label>
