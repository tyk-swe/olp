<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import type { PricingSource } from './pricingSources.js';

  let {
    source,
    name = $bindable(),
    url = $bindable(),
    enabled = $bindable(),
    busy,
    onSave,
    onCancel
  }: {
    source: PricingSource;
    name: string;
    url: string;
    enabled: boolean;
    busy: string;
    onSave: () => void;
    onCancel: () => void;
  } = $props();
</script>

<fieldset class="form-grid" disabled={busy === source.id}>
  <InputField label="Name" required data-edit-name bind:value={name} />
  <InputField
    label={`Document URL${source.format === 'catalog' ? ' (empty for the bundled catalog)' : ''}`}
    type="url"
    required={source.format === 'prices'}
    bind:value={url}
  />
  <CheckField label="Enabled" bind:checked={enabled} />
</fieldset>
<div class="form-actions">
  <Button variant="primary" small busy={busy === source.id} onclick={onSave}>
    {busy === source.id ? 'Saving…' : 'Save'}
  </Button>
  <Button variant="quiet" small disabled={Boolean(busy)} onclick={onCancel}>Cancel</Button>
</div>
