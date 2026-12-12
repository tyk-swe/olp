<script lang="ts">
  import InputField from '#lib/components/InputField.svelte';
  import { priceInputs, type PriceFieldValues } from './priceEntry.js';
  import PriceExtraFields from './PriceExtraFields.svelte';

  let { canEdit, values = $bindable() }: { canEdit: boolean; values: PriceFieldValues } = $props();
</script>

{#each priceInputs as field (field.key)}
  <InputField
    label={field.label}
    hint={field.help}
    inputmode="decimal"
    placeholder={field.placeholder}
    disabled={!canEdit}
    bind:value={values[field.key]}
  />
{/each}
<PriceExtraFields {canEdit} bind:values />
