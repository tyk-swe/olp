<script lang="ts">
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import { stringifyNativeJSON } from '#lib/nativeJson.js';
  import { downloadBlob } from '#lib/download.js';
  import { stateLabel } from '#lib/format.js';
  import {
    nativeCountFields,
    rerankRows,
    vectorRows
  } from './operationPresentation';

  let {
    operation,
    response,
    responseRaw,
    request
  }: {
    operation: string;
    response: unknown;
    responseRaw?: string;
    request?: Record<string, unknown>;
  } = $props();

  const vectors = $derived(
    operation === 'embeddings' ? vectorRows(response, request) : []
  );
  const ranks = $derived(
    operation === 'rerank' ? rerankRows(response, request) : []
  );
  const counts = $derived(
    operation === 'token_count' ? nativeCountFields(response) : []
  );
  const raw = $derived(responseRaw ?? stringifyNativeJSON(response));

  function download() {
    downloadBlob(
      new Blob([raw], { type: 'application/json' }),
      `${operation}-native-result.json`
    );
  }
</script>

<div class="operation-result">
  <h3>Operation result · {stateLabel(operation)}</h3>
  {#if operation === 'embeddings'}
    <p class="section-help">
      Native vector storage is retained. A declared dtype and logical dimension
      are shown separately from observed storage; unknown dimensions stay
      unknown. No vector is converted to float for display.
    </p>
    <ScrollTable label="Vector shapes">
      <table class="data-table">
        <thead>
          <tr>
            <th>Result</th><th>Input index</th><th>Layout / dtype</th><th>
              Logical shape
            </th><th>Storage shape</th>
          </tr>
        </thead>
        <tbody>
          {#each vectors as vector (vector.position)}
            <tr>
              <td>{vector.position + 1}</td>
              <td><code>{vector.inputIndex}</code></td>
              <td>{vector.layout} · {vector.dtype}</td>
              <td>{vector.logicalShape}</td>
              <td>{vector.storageShape}</td>
            </tr>
          {/each}
        </tbody>
      </table>
    </ScrollTable>
  {:else if operation === 'rerank'}
    <p class="section-help">
      Native rank order, input identity, scores, and ties are shown unchanged.
      Scores are not normalized or compared across models.
    </p>
    <ScrollTable label="Native ranked results">
      <table class="data-table">
        <thead>
          <tr>
            <th>Rank</th><th>Input index</th><th>Input ID</th><th>
              Native score
            </th>
          </tr>
        </thead>
        <tbody>
          {#each ranks as rank (rank.position)}
            <tr>
              <td>{rank.position + 1}</td>
              <td><code>{rank.inputIndex}</code></td>
              <td><code>{rank.inputId}</code></td>
              <td><code>{rank.score}</code></td>
            </tr>
          {/each}
        </tbody>
      </table>
    </ScrollTable>
  {:else if operation === 'token_count'}
    <p class="section-help">
      These are native counting-operation fields, separate from estimates and
      billed usage.
    </p>
    <dl class="detail-list">
      {#each counts as count (count.name)}
        <dt>{count.name}</dt>
        <dd><code>{count.value}</code></dd>
      {/each}
    </dl>
  {/if}
  <details>
    <summary>Native result JSON</summary>
    <p class="section-help">
      {responseRaw !== undefined
        ? 'Original provider JSON bytes, including numeric spelling and member order.'
        : 'Decoded JSON value; numeric spelling is retained when supplied by the current server.'}
    </p>
    <pre class="code-block" data-testid="native-operation-result">{raw}</pre>
    <button
      type="button"
      class="button button-secondary button-sm"
      onclick={download}
    >
      Download native result JSON
    </button>
  </details>
</div>

<style>
  .operation-result {
    display: grid;
    min-width: 0;
    gap: 0.75rem;
  }
  h3 {
    font-size: var(--text-body-sm);
    font-weight: 600;
  }
  .detail-list {
    margin-top: 0;
  }
  details {
    min-width: 0;
  }
  details > * + * {
    margin-top: 0.75rem;
  }
  .data-table {
    table-layout: fixed;
  }
  summary {
    cursor: pointer;
  }
  pre {
    white-space: pre;
  }
</style>
