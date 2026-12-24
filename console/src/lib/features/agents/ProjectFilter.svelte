<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import SelectField from '#lib/components/SelectField.svelte';

  let {
    projects,
    onFilter
  }: {
    projects: {
      data?: ReadonlyArray<{ id: string; name: string }>;
      isError: boolean;
      isFetching?: boolean;
      error: unknown;
      refetch: () => Promise<unknown>;
    };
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
<QueryError query={projects} />
