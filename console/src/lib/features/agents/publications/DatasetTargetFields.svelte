<script lang="ts">
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import type { DatasetTarget } from './datasetTarget.svelte.js';

  let { target }: { target: DatasetTarget } = $props();

  const projectOptions = $derived(target.projects.map(({ id, name }) => ({ value: id, label: name })));
  const datasetOptions = $derived(
    target.datasets.map((dataset) => {
      const project = target.source === 'logs' && target.projects.find((item) => item.id === dataset.project_id);
      const prefix = project ? project.name + ' / ' : '';
      return { value: dataset.id, label: `${prefix}${dataset.name} (${dataset.item_count} items)` };
    })
  );
</script>

<SelectField
  label="Target dataset"
  placeholder={target.canCreate ? 'Create new dataset…' : 'Choose a dataset…'}
  options={datasetOptions}
  required={!target.canCreate}
  error={target.datasetError}
  bind:value={target.selectedDatasetId}
/>

{#if !target.selectedDatasetId && target.canCreate}
  {#if target.offersProjects}
    <SelectField
      label="Project"
      placeholder="Choose a project…"
      options={projectOptions}
      required
      error={target.projectError}
      bind:value={target.selectedProjectId}
    />
  {/if}
  <InputField label="New dataset name" required error={target.nameError} bind:value={target.newDatasetName} />
{/if}
