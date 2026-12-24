<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import Dialog from '#lib/components/Dialog.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { readDestinationTest, sendDestinationTest, type DestinationTestView, type Destination } from './api';

  let { destination }: { destination: Destination } = $props();
  const action = useAction();
  let open = $state(false);
  let confirming = $state(false);
  let actionId = $state('');
  let result = $state.raw<DestinationTestView | null>(null);

  function show() {
    open = true;
    confirming = !actionId;
  }

  function send(id: string) {
    if (action.busy) return;
    actionId = id;
    confirming = false;
    result = null;
    return action.run(
      () => sendDestinationTest(destination.id, id),
      (value) => {
        result = value;
      },
      { key: 'send' }
    );
  }

  function confirm() {
    if (confirming && !action.busy) return send(crypto.randomUUID());
  }

  function refresh() {
    const id = actionId;
    return action.run(
      () => readDestinationTest(destination.id, id),
      (value) => {
        result = value;
      },
      { key: 'refresh' }
    );
  }

  $effect(() => {
    if (!open || confirming || result?.status !== 'pending' || action.busy) return;
    const timer = setTimeout(() => void refresh(), 1500);
    return () => clearTimeout(timer);
  });
</script>

<Button variant="quiet" small onclick={show}>
  {actionId ? 'Test status' : 'Send test'}
</Button>

{#if open}
  <Dialog
    title="Test notification"
    description={`Sends a test message to ${destination.name}.`}
    onClose={() => (open = false)}
  >
    {#snippet children(close)}
      {#if action.error}<Callout tone="danger">{action.error}</Callout>{/if}
      {#if confirming}
        <p>
          {actionId ? 'A new test could deliver another message.' : 'This does not trigger any notification rules.'}
        </p>
        <div class="form-actions">
          <Button data-autofocus onclick={close}>Cancel</Button>
          <Button variant="primary" onclick={confirm}>Send test</Button>
        </div>
      {:else}
        <div role="status">
          {#if result?.status === 'delivered'}
            <p>Test delivered.</p>
          {:else if result?.status === 'unconfirmed'}
            <p>Delivery unconfirmed. The receiver may have accepted the test.</p>
          {:else if result?.status === 'failed'}
            <p>Test delivery failed.</p>
          {:else if result?.status === 'missing'}
            <p>Result pending. No record found yet. You can retry the same test.</p>
          {:else if result?.status === 'pending'}
            <p>Result pending.</p>
          {:else if action.busy}
            <p>Sending test…</p>
          {/if}
          {#if result?.failure}<p>
              Error code: <code>{result.failure}</code>
            </p>{/if}
        </div>
        <div class="form-actions">
          <Button busy={action.key === 'refresh'} disabled={action.busy} onclick={refresh}>Refresh status</Button>
          {#if result?.status === 'missing' || (!result && !action.busy)}
            <Button busy={action.key === 'send'} disabled={action.busy} onclick={() => send(actionId)}>
              Retry same test
            </Button>
          {:else if result && result.status !== 'pending'}
            <Button busy={false} disabled={action.busy} onclick={() => (confirming = true)}>Start a new test</Button>
          {/if}
        </div>
      {/if}
    {/snippet}
  </Dialog>
{/if}

<style>
  .form-actions {
    justify-content: flex-end;
    margin-top: 1rem;
  }
</style>
