<script lang="ts">
  import { stateLabel } from '#lib/format.js';
  import OperationResult from './OperationResult.svelte';
  import PublicKeyField from './PublicKeyField.svelte';
  import {
    nativeDialects,
    runNativeOperation,
    type NativeOperation,
    type NativeOperationResult
  } from './nativeOperation';
  import { usePublicClientAction } from './usePublicClientAction.svelte';

  let {
    route,
    operation,
    requestText,
    dialect = $bindable('')
  }: {
    route: string;
    operation: NativeOperation;
    requestText: string;
    dialect?: string;
  } = $props();
  const options = $derived(nativeDialects(operation));
  $effect(() => {
    if (!options.includes(dialect)) dialect = options[0] ?? '';
  });
  let key = $state('');
  let result = $state<NativeOperationResult | null>(null);
  const client = usePublicClientAction(
    'The public native operation could not be completed.',
    () => {
      key = '';
    }
  );

  async function run() {
    if (client.busy) return;
    result = null;
    await client.run(
      (signal) =>
        runNativeOperation(operation, dialect, route, key, requestText, signal),
      (value) => {
        result = value;
      }
    );
  }

  function clear() {
    client.reset();
    result = null;
  }
</script>

<section class="card stack-card" aria-labelledby="native-client-heading">
  <h2 id="native-client-heading">
    Run a registered {stateLabel(operation)} operation
  </h2>
  <p class="section-help">
    Sends the Advanced request JSON above to a trusted registered dialect on
    this strict route. This action can bill provider work. The no-inference
    inspector stays separate.
  </p>
  <div class="form-grid">
    <div class="form-field">
      <label for="native-operation-dialect">Registered native dialect</label>
      <select id="native-operation-dialect" bind:value={dialect}>
        {#each options as option (option)}<option value={option}>
            {option}
          </option>{/each}
      </select>
    </div>
    <PublicKeyField
      id="native-operation-key"
      help="Held only in this tab and sent to the same-origin public API. The key must allow this route and inference operation."
      bind:value={key}
    />
  </div>
  {#if operation === 'embeddings'}
    <p class="section-help">
      This browser client explicitly requests <code>raw-vector-storage/1</code>
      and retains the native response bytes. Packed, integer, binary, sparse and multivector
      output is not converted to float arrays.
    </p>
  {/if}
  <div class="form-actions">
    <button
      type="button"
      class="button button-primary"
      onclick={run}
      disabled={client.busy || !key || !route || !dialect}
      aria-busy={client.busy || undefined}
    >
      {client.busy ? 'Running public operation…' : 'Run billable operation'}
    </button>
    {#if client.busy}<button
        type="button"
        class="button button-secondary"
        onclick={client.cancel}
      >
        Cancel delivery
      </button>{/if}
    {#if result}<button
        type="button"
        class="button button-quiet"
        onclick={clear}
      >
        Clear result
      </button>{/if}
  </div>
  {#if client.error}<p class="inline-problem" role="alert">
      {client.error}
    </p>{/if}
  {#if result}
    <OperationResult
      {operation}
      response={result.response}
      responseRaw={result.raw}
      request={result.request}
    />
  {/if}
</section>
