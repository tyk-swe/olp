<script lang="ts">
  import InputField from '#lib/components/InputField.svelte';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import type { MCPServer } from './serverApi.js';
  import type { ServerPricingField, ServerPricingForm } from './serverPricing.js';
  let {
    pricing = $bindable(),
    tools,
    errors
  }: {
    pricing: ServerPricingForm;
    tools: MCPServer['catalog']['tools'];
    errors: FieldErrors<ServerPricingField>;
  } = $props();
</script>

<fieldset>
  <legend>Pricing and limits</legend>
  <InputField label="Price per call" error={errors.unitPrice} bind:value={pricing.unitPrice} />
  <p class="inline-status">Blank means unpriced. Use 0 for free calls</p>
  {#each tools as tool (tool.name)}
    <InputField
      label={`${tool.name} price`}
      error={errors[`toolPrice:${tool.name}`]}
      bind:value={pricing.toolPrices[tool.name]}
    />
  {/each}
  <InputField
    label="Calls per minute"
    error={errors.callsPerMinute}
    required
    inputmode="numeric"
    bind:value={pricing.callsPerMinute}
  />
  <InputField
    label="Concurrent calls"
    error={errors.maxConcurrency}
    required
    inputmode="numeric"
    bind:value={pricing.maxConcurrency}
  />
  <InputField
    label="Calls per minute per key"
    error={errors.perKeyCallsPerMinute}
    required
    inputmode="numeric"
    bind:value={pricing.perKeyCallsPerMinute}
  />
  <InputField
    label="Concurrent calls per key"
    error={errors.perKeyMaxConcurrency}
    required
    inputmode="numeric"
    bind:value={pricing.perKeyMaxConcurrency}
  />
</fieldset>
