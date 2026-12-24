<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { bundledCatalogHint } from './pricingSourcePresentation.js';
  import type { PricingSourceFormat, ReferenceCatalog } from './pricingSources.js';

  let {
    name = $bindable(),
    format = $bindable(),
    url = $bindable(),
    ready,
    busy,
    catalog,
    onSubmit
  }: {
    name: string;
    format: PricingSourceFormat;
    url: string;
    ready: boolean;
    busy: boolean;
    catalog: ReferenceCatalog | undefined;
    onSubmit: (event: SubmitEvent) => void;
  } = $props();
  const formatLabels: Record<PricingSourceFormat, string> = {
    prices: 'Price list (JSON)',
    catalog: 'Signed reference catalog'
  };
</script>

<form class="card stack-card" onsubmit={onSubmit}>
  <h3>Add pricing source</h3>
  <fieldset class="form-grid" disabled={busy}>
    <InputField label="Source name" placeholder="e.g. Production mirror" required bind:value={name} />
    <SelectField label="Format" options={formatLabels} bind:value={format} />
    <InputField
      label={`Document URL${format === 'catalog' ? ' (optional)' : ''}`}
      hint={format === 'catalog'
        ? bundledCatalogHint(catalog)
        : 'A JSON price list, fetched through the egress policy.'}
      type="url"
      required={format === 'prices'}
      placeholder={format === 'catalog'
        ? 'https://raw.githubusercontent.com/tyk-swe/olp/main/internal/providers/catalog/catalog.json'
        : 'https://prices.example.com/openai.json'}
      full
      bind:value={url}
    />
  </fieldset>
  <Button type="submit" variant="primary" disabled={!ready} {busy}>
    {busy ? 'Creating…' : 'Create pricing source'}
  </Button>
</form>

<style>
  h3 {
    margin: 0;
    font-size: var(--text-title, 0.9375rem);
    font-weight: 600;
  }
</style>
