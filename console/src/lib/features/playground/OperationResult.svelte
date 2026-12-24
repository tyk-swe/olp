<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import { stringifyNativeJSON } from '#lib/nativeJson.js';
  import { downloadBlob } from '#lib/download.js';
  import { stateLabel } from '#lib/format.js';
  import { nativeCountFields, rerankRows, vectorRows } from './operationPresentation';

  let {
    operation,
    response,
    responseRaw,
    request
  }: { operation: string; response: unknown; responseRaw?: string; request?: Record<string, unknown> } = $props();

  const vectors = $derived(operation === 'embeddings' ? vectorRows(response, request) : []);
  const ranks = $derived(operation === 'rerank' ? rerankRows(response, request) : []);
  const counts = $derived(operation === 'token_count' ? nativeCountFields(response) : []);
  const raw = $derived(responseRaw ?? stringifyNativeJSON(response));

  function download() {
    downloadBlob(new Blob([raw], { type: 'application/json' }), `${operation}-native-result.json`);
  }
</script>

<div class="operation-result">
  <h3>Operation result · {stateLabel(operation)}</h3>
  {#if operation === 'embeddings'}
    <QueryTable
      emptyText="Vector dimensions appear here when embeddings are returned."
      rows={vectors}
      key={(vector) => vector.position}
      label="Vector shapes"
      tableClass="operation-table"
      columns={['Result', 'Input index', 'Layout / dtype', 'Logical shape', 'Storage shape']}
    >
      {#snippet row(vector)}
        <td>{vector.position + 1}</td>
        <td><code>{vector.inputIndex}</code></td>
        <td>{vector.layout} · {vector.dtype}</td>
        <td>{vector.logicalShape}</td>
        <td>{vector.storageShape}</td>
      {/snippet}
    </QueryTable>
  {:else if operation === 'rerank'}
    <QueryTable
      emptyText="Ranked results appear here after the request completes."
      rows={ranks}
      key={(rank) => rank.position}
      label="Native ranked results"
      tableClass="operation-table"
      columns={['Rank', 'Input index', 'Input ID', 'Native score']}
    >
      {#snippet row(rank)}
        <td>{rank.position + 1}</td>
        <td><code>{rank.inputIndex}</code></td>
        <td><code>{rank.inputId}</code></td>
        <td><code>{rank.score}</code></td>
      {/snippet}
    </QueryTable>
  {:else if operation === 'token_count'}
    <dl class="detail-list">
      {#each counts as count (count.name)}
        <dt>{count.name}</dt>
        <dd><code>{count.value}</code></dd>
      {/each}
    </dl>
  {/if}
  <details>
    <summary>Native result JSON</summary>
    <CodeBlock label="Native result JSON" class="native-json" data-testid="native-operation-result">{raw}</CodeBlock>
    <Button small onclick={download}>Download native result JSON</Button>
  </details>
</div>

<style>
  .operation-result {
    display: grid;
    min-width: 0;
    gap: 0.75rem;
  }
  .detail-list {
    margin-top: 0;
  }
  details {
    min-width: 0;
  }
  details > :global(* + *) {
    margin-top: 0.75rem;
  }
  .operation-result :global(.operation-table) {
    table-layout: fixed;
  }
  .operation-result :global(.native-json) {
    white-space: pre;
  }
</style>
