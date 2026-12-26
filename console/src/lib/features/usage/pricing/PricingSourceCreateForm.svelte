<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import FormRequiredLegend from '#lib/components/FormRequiredLegend.svelte';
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
    onSubmit,
    onCancel
  }: {
    name: string;
    format: PricingSourceFormat;
    url: string;
    ready: boolean;
    busy: boolean;
    catalog: ReferenceCatalog | undefined;
    onSubmit: (event: SubmitEvent) => void;
    onCancel?: () => void;
  } = $props();
  const formatLabels: Record<PricingSourceFormat, string> = {
    prices: 'Price list (JSON)',
    catalog: 'Signed reference catalog'
  };
</script>

<form class="stack" onsubmit={onSubmit}>
  <FormRequiredLegend />
  <fieldset class="form-grid" disabled={busy}>
    <InputField label="Source name" placeholder="e.g. Production mirror" required data-autofocus bind:value={name} />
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
  <div class="form-actions">
    {#if onCancel}
      <Button disabled={busy} onclick={onCancel}>Cancel</Button>
    {/if}
    <Button type="submit" variant="primary" disabled={!ready} {busy}>
      {busy ? 'Creating…' : 'Create pricing source'}
    </Button>
  </div>
</form>
