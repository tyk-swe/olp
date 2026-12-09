<script lang="ts">
  import CheckField from '#lib/components/CheckField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import InputField from '#lib/components/InputField.svelte';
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
  <InputField
    label="Owning project ID"
    error={errors.project}
    class="mono"
    bind:value={draft.project}
    required
    readonly={existing}
  />
  <InputField label="Route" bind:value={draft.route} required />
  <InputField label="Target ID" error={errors.target} class="mono" bind:value={draft.target} required />
  <SelectField label="Backend" options={retrievalBackendLabels} bind:value={draft.backend} />
  <InputField label="Backend resource" error={errors.resource} class="mono" bind:value={draft.resource} required />
</div>
<p class="section-help">
  Use the native Knowledge Base ID, full RAG corpus name or search index name configured as the route target's model.
</p>
<TextareaField
  label="Field mappings (JSON)"
  error={errors.fields}
  class="mono"
  bind:value={draft.fields}
  rows={5}
  spellcheck="false"
/>
<p class="section-help">
  Map logical filter keys under metadata. Azure also requires text and id fields; title, url and search fields are
  optional.
</p>
<TextareaField
  label="API-key grants (UUIDs, one per line)"
  error={errors.grants}
  class="mono"
  bind:value={draft.grants}
  rows={3}
  spellcheck="false"
/>
<p class="section-help">Only active keys in the owning project can receive access. An empty list grants no access.</p>
<CheckField label="Enable queries" bind:checked={draft.enabled} />
