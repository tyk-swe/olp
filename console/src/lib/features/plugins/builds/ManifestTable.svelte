<script lang="ts">
  import ScrollTable from '#lib/components/ScrollTable.svelte';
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

<ScrollTable label="Provider build details">
  <table class="data-table">
    <caption class="sr-only">Provider build details</caption>
    <thead>
      <tr>
        <th scope="col">Manifest</th>
        {#if prior}<th scope="col">Previous approval</th>{/if}
        <th scope="col">{staged ? 'Staged build' : 'Approved build'}</th>
      </tr>
    </thead>
    <tbody>
      {#each fields(manifest) as [label, items], i (label)}
        {@const before = prior?.[i]?.[1]}
        <tr>
          <th scope="row">
            {label}
            {#if before && JSON.stringify(before) !== JSON.stringify(items)}<div>Changed</div>{/if}
          </th>
          {#if before}<td class="pre-wrap">{@render values(before)}</td>{/if}
          <td class="pre-wrap">{@render values(items)}</td>
        </tr>
      {/each}
    </tbody>
  </table>
</ScrollTable>

<style>
  table {
    table-layout: fixed;
    min-width: 30rem;
  }
  th:first-child {
    width: 10rem;
  }
</style>
