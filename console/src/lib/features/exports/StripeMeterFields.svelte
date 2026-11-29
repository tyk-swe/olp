<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import type { ProjectMembership } from '#lib/domain/projects/api.js';
  import type { SinkDelivery } from './sinkSettings';
  import { stripeMeterValues } from './presentation';

  let {
    delivery = $bindable(),
    memberships,
    sinkStripeAdvanced
  }: {
    delivery: SinkDelivery;
    memberships: ProjectMembership[];
    sinkStripeAdvanced: boolean;
  } = $props();

  function removeCustomer(index: number) {
    if (delivery.format !== 'stripe') return;
    delivery = {
      ...delivery,
      customers: delivery.customers.filter((_, position) => position !== index)
    };
  }
  function addCustomer() {
    if (delivery.format !== 'stripe') return;
    delivery = {
      ...delivery,
      customers: [...delivery.customers, { project: '', customer: '' }]
    };
  }
</script>

{#if delivery.format === 'stripe'}
  <div class="form-field">
    <label for="sink-stripe-event">Stripe event name</label><input
      id="sink-stripe-event"
      bind:value={delivery.stripeEvent}
      required
      placeholder="olp.charge"
    />
  </div>
  <div class="form-field">
    <label for="sink-stripe-value">Meter value</label><select
      id="sink-stripe-value"
      bind:value={delivery.stripeValue}
    >
      {#each stripeMeterValues as option (option.value)}<option
          value={option.value}
        >
          {option.label}
        </option>{/each}
    </select>
  </div>
  <fieldset class="form-field full">
    <legend>Stripe customers</legend>
    {#each delivery.customers as row, i (i)}
      <div class="customer-row">
        <select aria-label="Project" bind:value={row.project}>
          {#each memberships as membership (membership.id)}<option
              value={membership.id}
            >
              {membership.name ?? membership.id}
            </option>{/each}
        </select><input
          aria-label="Stripe customer"
          class="mono"
          bind:value={row.customer}
          placeholder="cus_…"
        /><button
          class="button button-quiet button-icon button-sm"
          type="button"
          aria-label="Remove mapping"
          disabled={delivery.customers.length <= 1}
          onclick={() => removeCustomer(i)}
        >
          <NavIcon name="close" size={16} />
        </button>
      </div>
    {/each}
    <button
      class="button button-secondary button-sm add"
      type="button"
      onclick={addCustomer}
    >
      Add mapping
    </button>
  </fieldset>
  <div class="form-field full">
    <Advanced open={sinkStripeAdvanced}>
      <div class="form-grid">
        <div class="form-field">
          <label for="sink-stripe-customer-key"> Customer key </label><input
            id="sink-stripe-customer-key"
            class="mono"
            bind:value={delivery.stripeCustomerKey}
            placeholder="olp_project"
          />
        </div>
        <div class="form-field">
          <label for="sink-stripe-value-key">Value key</label><input
            id="sink-stripe-value-key"
            class="mono"
            bind:value={delivery.stripeValueKey}
            placeholder="olp_value"
          />
        </div>
      </div>
    </Advanced>
  </div>
{/if}

<style>
  fieldset {
    min-width: 0;
    margin: 0;
    padding: 0;
  }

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
