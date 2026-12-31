<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import type { ProjectMembership } from '#lib/domain/projects/api.js';
  import { stripeMeterValues } from './presentation';
  import type { SinkDelivery } from './sinkSettings';

  let {
    delivery = $bindable(),
    memberships,
    sinkStripeAdvanced
  }: { delivery: SinkDelivery; memberships: ProjectMembership[]; sinkStripeAdvanced: boolean } = $props();

  let customersFieldsetEl = $state<HTMLFieldSetElement>();

  function removeCustomer(index: number, origin?: Element | null) {
    if (delivery.format !== 'stripe') return;
    delivery = { ...delivery, customers: delivery.customers.filter((_, position) => position !== index) };
    void focusAfterRemoval({
      index,
      origin,
      container: () => customersFieldsetEl,
      getItems: () => customersFieldsetEl?.querySelectorAll<HTMLButtonElement>('[data-remove-customer]'),
      fallback: '[data-add-customer]'
    });
  }

  function addCustomer() {
    if (delivery.format !== 'stripe') return;
    delivery = { ...delivery, customers: [...delivery.customers, { project: '', customer: '' }] };
  }

  function removeMappingLabel(row: { project: string; customer: string }, index: number): string {
    const projectId = row.project.trim();
    const membership = projectId ? memberships.find((item) => item.id === projectId) : undefined;
    const projectLabel = (membership?.name ?? membership?.id ?? projectId).trim() || projectId;
    const customerId = row.customer.trim();

    if (projectLabel && customerId) return `Remove mapping for ${projectLabel} (${customerId})`;
    if (projectLabel) return `Remove mapping for ${projectLabel}`;
    if (customerId) return `Remove mapping for ${customerId}`;
    return `Remove mapping ${index + 1}`;
  }
</script>

{#if delivery.format === 'stripe'}
  <InputField label="Stripe event name" required placeholder="olp.charge" bind:value={delivery.stripeEvent} />
  <SelectField label="Meter value" options={stripeMeterValues} bind:value={delivery.stripeValue} />
  <fieldset class="form-field full" bind:this={customersFieldsetEl}>
    <legend>Stripe customers</legend>
    {#each delivery.customers as row, i (i)}
      <div class="customer-row">
        <SelectField
          compact
          label="Project"
          options={memberships.map((membership) => ({ value: membership.id, label: membership.name ?? membership.id }))}
          bind:value={row.project}
        />
        <InputField compact label="Stripe customer" class="mono" placeholder="cus_…" bind:value={row.customer} />
        <Button
          small
          icon
          variant="quiet"
          data-remove-customer
          aria-label={removeMappingLabel(row, i)}
          disabled={delivery.customers.length <= 1}
          onclick={(event) => removeCustomer(i, event.currentTarget)}
        >
          <NavIcon name="close" size={16} />
        </Button>
      </div>
    {/each}
    <div class="self-start"><Button small data-add-customer onclick={addCustomer}>Add mapping</Button></div>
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
  .customer-row {
    display: grid;
    grid-template-columns: minmax(0, 1fr) minmax(0, 1fr) auto;
    gap: 0.5rem;
    align-items: end;
  }
</style>
