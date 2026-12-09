<script lang="ts">
  import { tick } from 'svelte';
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { dateTimeLocalValue } from '#lib/format.js';
  import { dimensionLabels, type UsageDraft } from '#lib/features/usage/usageState.js';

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

<form class="card filters stack" aria-label="Usage filters" onsubmit={onApply}>
  <div class="presets" role="group" aria-label="Time range presets">
    {#each presets as preset (preset.label)}
      <Button
        small
        onclick={async (event) => {
          const form = event.currentTarget.form;
          applyPreset(preset.hours, preset.granularity);
          await tick();
          form?.requestSubmit();
        }}
      >
        {preset.label}
      </Button>
    {/each}
  </div>
  <div class="form-grid">
    <InputField label="From" type="datetime-local" required bind:value={draft.start} />
    <InputField label="To" type="datetime-local" required bind:value={draft.end} />
    <SelectField label="Break down by" options={dimensionLabels} bind:value={draft.dimension} />
    <SelectField label="Time buckets" options={{ hour: 'Hourly', day: 'Daily' }} bind:value={draft.granularity} />
  </div>
  <Advanced label="More filters" open={hasNarrowingFilters}>
    <div class="form-grid">
      <InputField label="Route" placeholder="All routes" bind:value={draft.route} />
      <InputField label="Provider ID" class="mono" placeholder="All providers" bind:value={draft.provider_id} />
      <InputField label="Model" placeholder="All models" bind:value={draft.model} />
      <InputField label="API key ID" class="mono" placeholder="All keys" bind:value={draft.api_key_id} />
      <InputField label="Operation" placeholder="All operations" bind:value={draft.operation} />
      <InputField label="Project ID" class="mono" placeholder="All projects" bind:value={draft.project_id} />
      <InputField label="Session ID" class="mono" placeholder="All sessions" bind:value={draft.session_id} />
      <InputField label="Attribution key" placeholder="e.g. team" bind:value={draft.attribution_key} />
      <InputField label="Attribution value" placeholder="Any value" bind:value={draft.attribution_value} />
    </div>
  </Advanced>
  <FormActions submit="Apply" onCancel={onReset} cancelLabel="Reset" />
</form>

<style>
  .filters {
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
