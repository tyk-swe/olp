<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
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
  }: { route: string; operation: NativeOperation; requestText: string; dialect?: string } = $props();
  const options = $derived(nativeDialects(operation));
  $effect(() => {
    if (!options.includes(dialect)) dialect = options[0] ?? '';
  });
  let key = $state('');
  let result = $state<NativeOperationResult | null>(null);
  const client = usePublicClientAction('The public native operation could not be completed.', () => {
    key = '';
  });

  async function run() {
    if (client.busy) return;
    result = null;
    await client.run(
      (signal) => runNativeOperation(operation, dialect, route, key, requestText, signal),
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
  <div class="form-grid">
    <SelectField
      label="Registered native dialect"
      bind:value={dialect}
      options={options.map((option) => ({ value: option, label: option }))}
    />
    <PublicKeyField help="Held only in this tab." bind:value={key} />
  </div>
  {#if operation === 'embeddings'}
    <p class="section-help">Keeps native vector bytes with <code>raw-vector-storage/1</code>.</p>
  {/if}
  <div class="form-actions">
    <Button variant="primary" onclick={run} busy={client.busy} disabled={!key || !route || !dialect}>
      {client.busy ? 'Running public operation…' : 'Run billable operation'}
    </Button>
    {#if client.busy}<Button onclick={client.cancel}>Cancel delivery</Button>{/if}
    {#if result}<Button variant="quiet" onclick={clear}>Clear result</Button>{/if}
  </div>
  <FormErrorSummary message={client.error} />
  {#if result}
    <OperationResult {operation} response={result.response} responseRaw={result.raw} request={result.request} />
  {/if}
</section>
