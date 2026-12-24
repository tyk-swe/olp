<script lang="ts">
  import QueryTable from '#lib/components/QueryTable.svelte';
  import type { Manifest } from '#lib/domain/plugins/api.js';

  let { manifest, previous, staged = false }: { manifest: Manifest; previous?: Manifest; staged?: boolean } = $props();

  function fields(build: Manifest) {
    return [
      ['Package', [build.name]],
      ['Source', [build.source]],
      ['Version', [build.version || 'Unspecified']],
      ['Package SHA-256', [build.package_digest]],
      ['Runtime SHA-256', [build.runtime_digest]],
      ['Pi', [build.pi ? 'Included' : 'Excluded']],
      ['Provider exports', build.providers],
      ['Declared origins', build.permissions.origins],
      ['Executables', build.permissions.executables],
      ['Files', build.permissions.files]
    ] as const;
  }

  const prior = $derived(previous && fields(previous));
</script>

{#snippet values(items: readonly string[])}
  {#each items as item, i (i)}
    <div><code>{item}</code></div>
  {:else}
    None
  {/each}
{/snippet}

<QueryTable
  emptyText="Build details appear when the manifest has been read."
  rows={fields(manifest)}
  key={([label]) => label}
  label="Provider build details"
  tableClass="manifest-table"
  columns={['Manifest', ...(prior ? ['Previous approval'] : []), staged ? 'Staged build' : 'Approved build']}
>
  {#snippet row([label, items], i)}
    {@const before = prior?.[i]?.[1]}
    <th scope="row">
      {label}
      {#if before && JSON.stringify(before) !== JSON.stringify(items)}<div>Changed</div>{/if}
    </th>
    {#if before}<td class="pre-wrap">{@render values(before)}</td>{/if}
    <td class="pre-wrap">{@render values(items)}</td>
  {/snippet}
</QueryTable>

<style>
  :global(.manifest-table) {
    table-layout: fixed;
    min-width: 30rem;
  }
  :global(.manifest-table th:first-child) {
    width: 10rem;
  }
</style>
