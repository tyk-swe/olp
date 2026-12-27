<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import JsonField from '#lib/components/JsonField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { parseJsonObject } from '#lib/editing/json.js';
  import { parseManualModelNames } from '#lib/features/providers/models/modelNames.js';
  import type { components } from '#lib/management/schema.js';
  const strategyLabels: Record<components['schemas']['RoutingStrategy'], string> = {
    weighted: 'Weighted',
    price: 'Price',
    latency: 'Latency',
    throughput: 'Throughput',
    capacity: 'Capacity headroom',
    bounded_cost: 'Bounded cost'
  };
  let {
    value = $bindable('{}'),
    id = 'routing-preferences',
    disabled = false,
    constraintsOnly = false,
    onChange = () => {}
  }: {
    value?: string;
    id?: string;
    disabled?: boolean;
    constraintsOnly?: boolean;
    onChange?: (value: string) => void;
  } = $props();
  function read(): Record<string, unknown> {
    return parseJsonObject(value) ?? {};
  }
  const current = $derived.by(() => {
    void value;
    return read();
  });
  function set(key: string, field: unknown) {
    const next = read();
    if (field === undefined) delete next[key];
    else next[key] = field;
    value = JSON.stringify(next, null, 2);
    onChange(value);
  }
  function list(key: string, field: string) {
    set(key, field.trim() ? parseManualModelNames(field) : undefined);
  }
  function joined(key: string) {
    const field = current[key];
    return Array.isArray(field) ? field.join(', ') : '';
  }
  /** The price ceiling is one nested object, so it is read and written whole. */
  function ceiling(): Record<string, unknown> {
    const field = current.max_price;
    return field && typeof field === 'object' && !Array.isArray(field) ? (field as Record<string, unknown>) : {};
  }
  function price(key: string) {
    const field = ceiling()[key];
    return typeof field === 'string' ? field : '';
  }
  function setPrice(key: string, field: string) {
    const next = { ...ceiling() };
    if (field.trim()) next[key] = field.trim();
    else delete next[key];
    set('max_price', Object.keys(next).length ? next : undefined);
  }
  function count(key: string) {
    const field = current[key];
    return typeof field === 'number' ? String(field) : '';
  }
  function setCount(key: string, field: string) {
    const parsed = Number(field.trim());
    set(key, field.trim() && Number.isInteger(parsed) && parsed > 0 ? parsed : undefined);
  }
  const customised = Object.keys(read()).some((key) => key !== 'strategy' && key !== 'allow_fallbacks');
  const selectorHint = 'Comma-separated vendor:<slug> or provider:<uuid> tokens.';
  const listFields = $derived([
    {
      key: 'only',
      label: 'Only these vendors or connections',
      placeholder: 'vendor:deepseek, provider:UUID',
      hint: selectorHint
    },
    {
      key: 'ignore',
      label: 'Exclude vendors or connections',
      placeholder: 'vendor:deepseek, provider:UUID',
      hint: selectorHint
    },
    ...(constraintsOnly
      ? []
      : [
          { key: 'order', label: 'Preferred order', placeholder: 'vendor:deepseek, provider:UUID', hint: selectorHint }
        ]),
    { key: 'regions', label: 'Allowed regions', placeholder: 'us-east, eu-west', hint: undefined },
    { key: 'quantizations', label: 'Allowed quantizations', placeholder: 'fp8, int4', hint: undefined }
  ]);
  const priceFields = [
    {
      key: 'input_per_million',
      label: 'Max input price per million',
      unit: 'USD / 1M',
      unitLabel: 'US dollars per million tokens'
    },
    {
      key: 'output_per_million',
      label: 'Max output price per million',
      unit: 'USD / 1M',
      unitLabel: 'US dollars per million tokens'
    },
    { key: 'unit_price', label: 'Max unit price', unit: 'USD / unit', unitLabel: 'US dollars per unit' }
  ] as const;
</script>

{#snippet more()}
  <div class="fields">
    {#each listFields as field (field.key)}
      <InputField
        label={field.label}
        value={joined(field.key)}
        placeholder={field.placeholder}
        hint={field.hint}
        oninput={(e) => list(field.key, e.currentTarget.value)}
      />
    {/each}
  </div>
  <div class="checks">
    {#each [{ key: 'deny_data_collection', label: 'Require no data collection' }, { key: 'require_zero_data_retention', label: 'Require zero data retention' }, { key: 'require_parameters', label: 'Require declared parameter support' }] as field (field.key)}
      <CheckField
        label={field.label}
        checked={current[field.key] === true}
        onchange={(e) => set(field.key, e.currentTarget.checked || undefined)}
      />
    {/each}
  </div>
  <div class="group" role="group" aria-labelledby="{id}-price-heading">
    <p class="group-heading" id="{id}-price-heading">Price ceiling</p>
    <div class="fields">
      {#each priceFields as field (field.key)}
        <InputField
          label={field.label}
          value={price(field.key)}
          inputmode="decimal"
          placeholder="No ceiling"
          unit={field.unit}
          unitLabel={field.unitLabel}
          oninput={(e) => setPrice(field.key, e.currentTarget.value)}
        />
      {/each}
      <InputField
        label="Maximum cost per request"
        value={typeof current.max_cost === 'string' ? current.max_cost : ''}
        inputmode="decimal"
        placeholder="No ceiling"
        unit="USD"
        unitLabel="US dollars per request"
        oninput={(e) => set('max_cost', e.currentTarget.value.trim() || undefined)}
      />
    </div>
  </div>
  {#if !constraintsOnly}
    <div class="group" role="group" aria-labelledby="{id}-performance-heading">
      <p class="group-heading" id="{id}-performance-heading">Performance</p>
      <div class="fields">
        <InputField
          label="Preferred maximum latency"
          value={count('preferred_max_latency_ms')}
          type="number"
          min="1"
          step="1"
          placeholder="No preference"
          unit="ms"
          unitLabel="milliseconds"
          oninput={(e) => setCount('preferred_max_latency_ms', e.currentTarget.value)}
        />
        <InputField
          label="Preferred minimum throughput"
          value={count('preferred_min_throughput')}
          type="number"
          min="1"
          step="1"
          placeholder="No preference"
          unit="tokens/s"
          unitLabel="tokens per second"
          oninput={(e) => setCount('preferred_min_throughput', e.currentTarget.value)}
        />
      </div>
    </div>
  {/if}
  <Advanced label="Edit as JSON">
    <JsonField
      label="Preferences JSON"
      rootType="object"
      template={'{\n  "strategy": "latency",\n  "allow_fallbacks": true\n}'}
      bind:value
      onValueChange={(next) => onChange(next)}
      rows={8}
    />
  </Advanced>
{/snippet}

<fieldset {disabled}>
  <legend>
    {constraintsOnly ? 'Required constraints' : 'Routing preferences'}
  </legend>
  {#if !constraintsOnly}
    <div class="fields">
      <SelectField
        label="Strategy"
        value={String(current.strategy ?? '')}
        onchange={(e) => set('strategy', e.currentTarget.value || undefined)}
        placeholder="Use configured default"
        options={strategyLabels}
      />
      <SelectField
        label="Fallback attempts"
        value={current.allow_fallbacks === true ? 'true' : current.allow_fallbacks === false ? 'false' : ''}
        onchange={(e) => set('allow_fallbacks', e.currentTarget.value ? e.currentTarget.value === 'true' : undefined)}
        placeholder="Use configured default"
        options={[
          { value: 'true', label: 'Allow fallback attempts' },
          { value: 'false', label: 'Disable fallback' }
        ]}
      />
    </div>
  {/if}
  {#if constraintsOnly}
    {@render more()}
  {:else}
    <Advanced label="More routing options" open={customised}>
      {@render more()}
    </Advanced>
  {/if}
</fieldset>

<style>
  fieldset {
    display: grid;
    gap: var(--space);
  }
  .fields {
    display: grid;
    grid-template-columns: repeat(auto-fill, minmax(min(14rem, 100%), 1fr));
    gap: var(--space);
  }
  .checks {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem 1.25rem;
  }
  .group {
    display: grid;
    gap: 0.75rem;
  }
  .group-heading {
    font-size: var(--text-body-sm);
    font-weight: 600;
  }
</style>
