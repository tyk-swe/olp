<script lang="ts">
  import { tick } from 'svelte';
  import Advanced from '#lib/components/Advanced.svelte';
  import { dateTimeLocalValue } from '#lib/format.js';
  import {
    dimensionLabels,
    type UsageDraft
  } from '#lib/features/usage/usageState.js';

  let {
    draft = $bindable(),
    hasNarrowingFilters,
    onApply,
    onReset
  }: {
    draft: UsageDraft;
    hasNarrowingFilters: boolean;
    onApply: (event: SubmitEvent) => void;
    onReset: () => void;
  } = $props();

  const presets = [
    { label: 'Last 24h', hours: 24, granularity: 'hour' as const },
    { label: 'Last 7d', hours: 24 * 7, granularity: 'day' as const },
    { label: 'Last 30d', hours: 24 * 30, granularity: 'day' as const }
  ];

  function applyPreset(hours: number, granularity: 'hour' | 'day') {
    const end = new Date();
    const start = new Date(end.valueOf() - hours * 60 * 60 * 1000);
    draft.start = dateTimeLocalValue(start.toISOString());
    draft.end = dateTimeLocalValue(end.toISOString());
    draft.granularity = granularity;
  }
</script>

<form class="card filters" aria-label="Usage filters" onsubmit={onApply}>
  <div class="presets" role="group" aria-label="Time range presets">
    {#each presets as preset (preset.label)}
      <button
        class="button button-secondary button-sm"
        type="button"
        onclick={async (event) => {
          const form = event.currentTarget.form;
          applyPreset(preset.hours, preset.granularity);
          await tick();
          form?.requestSubmit();
        }}
      >
        {preset.label}
      </button>
    {/each}
  </div>
  <div class="form-grid">
    <label class="form-field">
      From <input bind:value={draft.start} type="datetime-local" required />
    </label>
    <label class="form-field">
      To <input bind:value={draft.end} type="datetime-local" required />
    </label>
    <label class="form-field">
      Break down by <select bind:value={draft.dimension}>
        {#each Object.entries(dimensionLabels) as [value, label] (value)}
          <option {value}>{label}</option>
        {/each}
      </select>
    </label>
    <label class="form-field">
      Time buckets <select bind:value={draft.granularity}>
        <option value="hour">Hourly</option><option value="day">Daily</option>
      </select>
    </label>
  </div>
  <Advanced label="More filters" open={hasNarrowingFilters}>
    <div class="form-grid">
      <label class="form-field">
        Route <input bind:value={draft.route} placeholder="All routes" />
      </label>
      <label class="form-field">
        Provider ID <input
          bind:value={draft.provider_id}
          class="mono"
          placeholder="All providers"
        />
      </label>
      <label class="form-field">
        Model <input bind:value={draft.model} placeholder="All models" />
      </label>
      <label class="form-field">
        API key ID <input
          bind:value={draft.api_key_id}
          class="mono"
          placeholder="All keys"
        />
      </label>
      <label class="form-field">
        Operation <input
          bind:value={draft.operation}
          placeholder="All operations"
        />
      </label>
      <label class="form-field">
        Project ID <input
          bind:value={draft.project_id}
          class="mono"
          placeholder="All projects"
        />
      </label>
      <label class="form-field">
        Session ID <input
          bind:value={draft.session_id}
          class="mono"
          placeholder="All sessions"
        />
      </label>
      <label class="form-field">
        Attribution key <input
          bind:value={draft.attribution_key}
          placeholder="e.g. team"
        />
      </label>
      <label class="form-field">
        Attribution value <input
          bind:value={draft.attribution_value}
          placeholder="Any value"
        />
      </label>
    </div>
  </Advanced>
  <div class="form-actions">
    <button class="button button-primary" type="submit">Apply</button><button
      class="button button-secondary"
      type="button"
      onclick={onReset}
    >
      Reset
    </button>
  </div>
</form>

<style>
  .filters {
    display: grid;
    gap: var(--space);
    margin-top: 1.5rem;
    padding: var(--pad-card);
  }
  .presets {
    display: flex;
    flex-wrap: wrap;
    gap: var(--space-tight);
  }
  .filters .form-grid {
    grid-template-columns: repeat(auto-fill, minmax(min(100%, 13rem), 1fr));
  }
</style>
