<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import { parseJsonObject } from '#lib/editing/json.js';
  import { parseManualModelNames } from '#lib/features/providers/modelNames.js';
  import type { components } from '#lib/management/schema.js';
  const strategyLabels: Record<
    components['schemas']['RoutingStrategy'],
    string
  > = {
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
    return field && typeof field === 'object' && !Array.isArray(field)
      ? (field as Record<string, unknown>)
      : {};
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
    set(
      key,
      field.trim() && Number.isInteger(parsed) && parsed > 0
        ? parsed
        : undefined
    );
  }
  const customised = Object.keys(read()).some(
    (key) => key !== 'strategy' && key !== 'allow_fallbacks'
  );
  const listFields = $derived([
    {
      key: 'only',
      label: 'Only these vendors or connections',
      hint: 'vendor:deepseek, provider:UUID'
    },
    {
      key: 'ignore',
      label: 'Exclude vendors or connections',
      hint: 'vendor:deepseek, provider:UUID'
    },
    ...(constraintsOnly
      ? []
      : [
          {
            key: 'order',
            label: 'Preferred order',
            hint: 'vendor:deepseek, provider:UUID'
          }
        ]),
    { key: 'regions', label: 'Allowed regions', hint: 'us-east, eu-west' },
    { key: 'quantizations', label: 'Allowed quantizations', hint: 'fp8, int4' }
  ]);
</script>

{#snippet more()}
  <div class="fields">
    {#each listFields as field (field.key)}
      <div class="form-field">
        <label for="{id}-{field.key}">{field.label}</label><input
          id="{id}-{field.key}"
          value={joined(field.key)}
          placeholder={field.hint}
          oninput={(e) => list(field.key, e.currentTarget.value)}
        />
      </div>
    {/each}
  </div>
  <div class="checks">
    {#each [{ key: 'deny_data_collection', label: 'Require no data collection' }, { key: 'require_zero_data_retention', label: 'Require zero data retention' }, { key: 'require_parameters', label: 'Require declared parameter support' }] as field (field.key)}
      <label class="check-field">
        <input
          type="checkbox"
          checked={current[field.key] === true}
          onchange={(e) => set(field.key, e.currentTarget.checked || undefined)}
        />{field.label}
      </label>
    {/each}
  </div>
  <div class="group" role="group" aria-labelledby="{id}-price-heading">
    <p class="group-heading" id="{id}-price-heading">Price ceiling</p>
    <div class="fields">
      {#each [{ key: 'input_per_million', label: 'Max input price per million' }, { key: 'output_per_million', label: 'Max output price per million' }, { key: 'unit_price', label: 'Max unit price' }] as field (field.key)}
        <div class="form-field">
          <label for="{id}-{field.key}">{field.label}</label><input
            id="{id}-{field.key}"
            value={price(field.key)}
            inputmode="decimal"
            placeholder="No ceiling"
            oninput={(e) => setPrice(field.key, e.currentTarget.value)}
          />
        </div>
      {/each}
      <div class="form-field">
        <label for="{id}-max-cost">Maximum cost per request</label><input
          id="{id}-max-cost"
          value={typeof current.max_cost === 'string' ? current.max_cost : ''}
          inputmode="decimal"
          placeholder="No ceiling"
          oninput={(e) =>
            set('max_cost', e.currentTarget.value.trim() || undefined)}
        />
      </div>
    </div>
    <p class="section-help">
      Decimal amounts in the model's own currency. A target priced above any
      ceiling you set is excluded, and the maximum cost compares each target's
      worst-case request cost.
    </p>
  </div>
  {#if !constraintsOnly}
    <div class="group" role="group" aria-labelledby="{id}-performance-heading">
      <p class="group-heading" id="{id}-performance-heading">Performance</p>
      <div class="fields">
        <div class="form-field">
          <label for="{id}-preferred_max_latency_ms">
            Preferred maximum latency
          </label><input
            id="{id}-preferred_max_latency_ms"
            value={count('preferred_max_latency_ms')}
            type="number"
            min="1"
            step="1"
            placeholder="No preference"
            oninput={(e) =>
              setCount('preferred_max_latency_ms', e.currentTarget.value)}
          />
        </div>
        <div class="form-field">
          <label for="{id}-preferred_min_throughput">
            Preferred minimum throughput
          </label><input
            id="{id}-preferred_min_throughput"
            value={count('preferred_min_throughput')}
            type="number"
            min="1"
            step="1"
            placeholder="No preference"
            oninput={(e) =>
              setCount('preferred_min_throughput', e.currentTarget.value)}
          />
        </div>
      </div>
      <p class="section-help">
        Latency in milliseconds and throughput in output tokens per second,
        measured from recent traffic. These order the attempts and never exclude
        a target on their own.
      </p>
    </div>
  {/if}
  <Advanced label="Edit as JSON">
    <div class="form-field">
      <label for="{id}-json">Preferences JSON</label><textarea
        id="{id}-json"
        class="mono"
        bind:value
        oninput={() => onChange(value)}
        rows="8"
        spellcheck="false"></textarea>
      <small>
        Every control above writes into this document. Edit it directly to set
        fields the form does not render.
      </small>
    </div>
  </Advanced>
{/snippet}

<fieldset {disabled}>
  <legend>
    {constraintsOnly ? 'Required constraints' : 'Routing preferences'}
  </legend>
  {#if !constraintsOnly}
    <div class="fields">
      <div class="form-field">
        <label for="{id}-strategy">Strategy</label><select
          id="{id}-strategy"
          value={String(current.strategy ?? '')}
          onchange={(e) => set('strategy', e.currentTarget.value || undefined)}
        >
          <option value="">Use configured default</option>
          {#each Object.entries(strategyLabels) as [value, label] (value)}
            <option {value}>{label}</option>
          {/each}
        </select>
      </div>
      <div class="form-field">
        <label for="{id}-fallbacks">Fallback attempts</label><select
          id="{id}-fallbacks"
          value={current.allow_fallbacks === true
            ? 'true'
            : current.allow_fallbacks === false
              ? 'false'
              : ''}
          onchange={(e) =>
            set(
              'allow_fallbacks',
              e.currentTarget.value
                ? e.currentTarget.value === 'true'
                : undefined
            )}
        >
          <option value="">Use configured default</option><option value="true">
            Allow fallback attempts
          </option><option value="false">Disable fallback</option>
        </select>
      </div>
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
    min-width: 0;
    gap: var(--space);
    margin: 0;
    padding: 0;
  }
  legend {
    margin-bottom: 0.75rem;
    font-weight: 600;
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
