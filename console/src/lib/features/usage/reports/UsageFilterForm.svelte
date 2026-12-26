<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import DateTimeField from '#lib/components/DateTimeField.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { apiKeyOptions, projectOptions, providerOptions, routeSlugOptions } from '#lib/domain/options.js';
  import { dateTimeLocalValue } from '#lib/format.js';
  import { dimensionLabels, type UsageDraft } from './usageState.js';
  import AttributionFilterBuilder from '#lib/features/usage/AttributionFilterBuilder.svelte';

  let {
    draft = $bindable(),
    hasNarrowingFilters,
    onApply,
    onReset
  }: {
    draft: UsageDraft;
    hasNarrowingFilters: boolean;
    onApply: (range?: Pick<UsageDraft, 'start' | 'end'>) => void;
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
    draft.start = dateTimeLocalValue(start);
    draft.end = dateTimeLocalValue(end);
    draft.granularity = granularity;
    onApply({ start: start.toISOString(), end: end.toISOString() });
  }

  const needsExplicitBreakdownKey = $derived(
    draft.dimension === 'attribution' && draft.attributions.filter((row) => row.key.trim()).length !== 1
  );

  function submit(event: SubmitEvent) {
    event.preventDefault();
    onApply();
  }
</script>

<form class="card report-filters" aria-label="Usage filters" onsubmit={submit}>
  <div class="presets" role="group" aria-label="Time range presets">
    {#each presets as preset (preset.label)}
      <Button small onclick={() => applyPreset(preset.hours, preset.granularity)}>
        {preset.label}
      </Button>
    {/each}
  </div>
  <div class="form-grid">
    <DateTimeField label="From" required bind:value={draft.start} />
    <DateTimeField label="To" required bind:value={draft.end} />
    <SelectField label="Break down by" options={dimensionLabels} bind:value={draft.dimension} />
    <SelectField label="Time buckets" options={{ hour: 'Hourly', day: 'Daily' }} bind:value={draft.granularity} />
  </div>
  <Advanced label="More filters" open={hasNarrowingFilters}>
    <div class="form-grid">
      <FormField label="Route">
        {#snippet control(attributes)}
          <EntityPicker {...attributes} source={routeSlugOptions} emptyLabel="All routes" bind:value={draft.route} />
        {/snippet}
      </FormField>
      <FormField label="Provider">
        {#snippet control(attributes)}
          <EntityPicker
            {...attributes}
            source={providerOptions}
            emptyLabel="All providers"
            bind:value={draft.provider_id}
          />
        {/snippet}
      </FormField>
      <InputField label="Model" placeholder="All models" bind:value={draft.model} />
      <FormField label="API key">
        {#snippet control(attributes)}
          <EntityPicker {...attributes} source={apiKeyOptions} emptyLabel="All keys" bind:value={draft.api_key_id} />
        {/snippet}
      </FormField>
      <InputField label="Operation" placeholder="All operations" bind:value={draft.operation} />
      <FormField label="Project">
        {#snippet control(attributes)}
          <EntityPicker
            {...attributes}
            source={projectOptions}
            emptyLabel="All projects"
            bind:value={draft.project_id}
          />
        {/snippet}
      </FormField>
      <InputField label="Session ID" class="mono" placeholder="All sessions" bind:value={draft.session_id} />
      {#if needsExplicitBreakdownKey}
        <InputField label="Breakdown attribution key" placeholder="e.g. team" bind:value={draft.attribution_key} />
      {/if}
      <AttributionFilterBuilder
        bind:rows={draft.attributions}
        bind:match={draft.attribution_match}
        namePrefix="usage_attribution"
      />
    </div>
  </Advanced>
  <FormActions submit="Apply" onCancel={onReset} cancelLabel="Reset" />
</form>

<style>
  .presets {
    display: flex;
    flex-wrap: wrap;
    gap: var(--space-tight);
  }
</style>
