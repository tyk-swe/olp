<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { errorMessage } from '#lib/management/http.js';

  let {
    projects,
    onFilter
  }: {
    projects: { data?: ReadonlyArray<{ id: string; name: string }>; error: unknown };
    onFilter: (project: string) => void;
  } = $props();

  let project = $state('');
</script>

<form
  class="filter-bar"
  onsubmit={(event) => {
    event.preventDefault();
    onFilter(project);
  }}
>
  <SelectField
    label="Project"
    placeholder="All authorized projects"
    options={(projects.data ?? []).map((value) => ({ value: value.id, label: value.name }))}
    bind:value={project}
  />
  <Button type="submit">Filter</Button>
</form>
{#if projects.error}
  <Callout tone="danger">{errorMessage(projects.error)}</Callout>
{/if}
