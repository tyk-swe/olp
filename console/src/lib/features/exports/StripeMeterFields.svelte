<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import type { ProjectMembership } from '#lib/domain/projects/api.js';
  import { stripeMeterValues } from './presentation';
  import type { SinkDelivery } from './sinkSettings';

  let {
    delivery = $bindable(),
    memberships,
    sinkStripeAdvanced
  }: { delivery: SinkDelivery; memberships: ProjectMembership[]; sinkStripeAdvanced: boolean } = $props();

  function removeCustomer(index: number) {
    if (delivery.format !== 'stripe') return;
    delivery = { ...delivery, customers: delivery.customers.filter((_, position) => position !== index) };
  }

  function addCustomer() {
    if (delivery.format !== 'stripe') return;
    delivery = { ...delivery, customers: [...delivery.customers, { project: '', customer: '' }] };
  }
</script>

{#if delivery.format === 'stripe'}
  <InputField label="Stripe event name" required placeholder="olp.charge" bind:value={delivery.stripeEvent} />
  <SelectField label="Meter value" options={stripeMeterValues} bind:value={delivery.stripeValue} />
  <fieldset class="form-field full">
    <legend>Stripe customers</legend>
    {#each delivery.customers as row, i (i)}
      <div class="customer-row">
        <select aria-label="Project" bind:value={row.project}>
          {#each memberships as membership (membership.id)}
            <option value={membership.id}>{membership.name ?? membership.id}</option>
          {/each}
        </select>
        <input aria-label="Stripe customer" class="mono" bind:value={row.customer} placeholder="cus_…" />
        <Button
          small
          icon
          variant="quiet"
          aria-label="Remove mapping"
          disabled={delivery.customers.length <= 1}
          onclick={() => removeCustomer(i)}
        >
          <NavIcon name="close" size={16} />
        </Button>
      </div>
    {/each}
    <div class="add"><Button small onclick={addCustomer}>Add mapping</Button></div>
  </fieldset>
  <div class="form-field full">
    <Advanced open={sinkStripeAdvanced}>
      <div class="form-grid">
        <InputField
          label="Customer key"
          class="mono"
          placeholder="olp_project"
          bind:value={delivery.stripeCustomerKey}
        />
        <InputField label="Value key" class="mono" placeholder="olp_value" bind:value={delivery.stripeValueKey} />
      </div>
    </Advanced>
  </div>
{/if}

<style>
  legend {
    margin-bottom: 0.375rem;
    font-weight: 500;
  }

  .customer-row {
    display: flex;
    gap: 0.5rem;
    align-items: center;
  }

  .form-field .customer-row > :is(select, input) {
    flex: 1;
    min-width: 0;
  }

  .add {
    justify-self: start;
  }
</style>
