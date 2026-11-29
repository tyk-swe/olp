<script lang="ts">
  import { priceInputs, type PriceFieldValues } from './priceEntry';
  import PriceExtraFields from './PriceExtraFields.svelte';

  let {
    idPrefix,
    canEdit,
    values = $bindable()
  }: {
    idPrefix: string;
    canEdit: boolean;
    values: PriceFieldValues;
  } = $props();
</script>

{#each priceInputs as field (field.key)}
  <div class="form-field">
    <label for={`${idPrefix}-${field.id}`}>{field.label}</label><input
      id={`${idPrefix}-${field.id}`}
      bind:value={values[field.key]}
      inputmode="decimal"
      placeholder={field.placeholder}
      disabled={!canEdit}
    />{#if field.help}<small>{field.help}</small>{/if}
  </div>
{/each}
<PriceExtraFields {idPrefix} {canEdit} bind:values />
