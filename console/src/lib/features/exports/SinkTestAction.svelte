<script lang="ts">
  import { onDestroy } from 'svelte';
  import { handoffFocusOnUnmount, restoreFocusAfterUnmount } from '#lib/a11y/focusHandoff.js';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import Dialog from '#lib/components/Dialog.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { errorMessage } from '#lib/management/http.js';

  export type TestDeliveryResult = { status: 'delivered' | 'failed'; duration_ms: number; error_code?: string };

  type FailureCopy = { title: string; guidance: string };

  let {
    sinkName,
    runTest,
    label = 'Send test',
    variant = 'quiet',
    small = true,
    disabled = false,
    note = '',
    presentation = 'modal'
  }: {
    sinkName: string;
    runTest: (signal: AbortSignal) => Promise<TestDeliveryResult>;
    label?: string;
    variant?: 'primary' | 'secondary' | 'quiet' | 'danger';
    small?: boolean;
    disabled?: boolean;
    note?: string;
    presentation?: 'modal' | 'inline';
  } = $props();

  const failureDetails: Record<string, FailureCopy> = {
    endpoint: {
      title: 'Destination URL was rejected',
      guidance: 'Verify the destination URL and confirm it is permitted by the installation egress policy.'
    },
    credential: {
      title: 'Sink credentials are invalid or incomplete',
      guidance: 'Check that the configured credential fields or signing secret are valid and complete.'
    },
    timeout: {
      title: 'Destination timed out',
      guidance: 'The destination did not respond within 15 seconds. Check network latency or firewall rules.'
    },
    network: {
      title: 'Could not reach the destination',
      guidance: 'Could not connect to the destination. Verify DNS resolution, TLS certificates, and reachability.'
    },
    status: {
      title: 'Destination returned an error response',
      guidance: 'The destination returned a non-2xx HTTP status. Check authentication headers, path, and intake quotas.'
    },
    otlp_response: {
      title: 'OTLP endpoint returned an unreadable response',
      guidance: 'The OTLP endpoint returned an unreadable protobuf response. Verify the /v1/logs OTLP URL.'
    },
    otlp_rejected: {
      title: 'OTLP collector rejected the test event',
      guidance: 'The OTLP collector rejected the test log record. Check collector schema and ingestion rules.'
    },
    authentication: {
      title: 'Cloud storage authentication failed',
      guidance: 'Cloud storage authentication failed. Verify the configured credentials or workload identity.'
    },
    unmapped: {
      title: 'Test event could not be formatted for this sink',
      guidance: 'The sink could not map the synthetic test record. Check sink settings and project mappings.'
    }
  };

  const fallbackFailure: FailureCopy = {
    title: 'Test delivery failed',
    guidance: 'Check the destination URL, credentials, and sink settings, then try again.'
  };

  const id = $props.id();
  const triggerId = `${id}-trigger`;
  const action = useAction();
  let open = $state(false);
  let canceled = $state(false);
  let result = $state.raw<TestDeliveryResult | null>(null);
  let panelEl = $state<HTMLElement>();
  let controller: AbortController | null = null;

  function abortActive() {
    action.cancel();
    if (controller) {
      controller.abort();
      controller = null;
    }
  }

  onDestroy(() => {
    abortActive();
  });

  function execute() {
    if (action.busy) return;
    controller?.abort();
    const currentController = new AbortController();
    controller = currentController;
    result = null;
    canceled = false;
    void action
      .run(
        () => runTest(currentController.signal),
        (value) => {
          result = value;
        },
        { key: 'test', failure: (cause) => errorMessage(cause, 'The test delivery could not be completed.') }
      )
      .finally(() => {
        if (controller === currentController) controller = null;
      });
  }

  function show() {
    open = true;
    execute();
  }

  function cancelTest(origin?: Element | null) {
    abortActive();
    result = null;
    canceled = true;
    if (presentation === 'inline') {
      void restoreFocusAfterUnmount('[data-inline-dismiss]', { origin, container: () => panelEl });
    }
  }

  function close() {
    abortActive();
    result = null;
    canceled = false;
    open = false;
  }

  const failure = $derived<FailureCopy>(
    result?.error_code ? (failureDetails[result.error_code] ?? fallbackFailure) : fallbackFailure
  );
</script>

{#snippet testStatus()}
  {#if note}<p class="test-note">{note}</p>{/if}
  {#if action.error}<Callout tone="danger">{action.error}</Callout>{/if}
  <div class="test-status" role="status">
    {#if action.busy}
      <p>Sending test event…</p>
    {:else if canceled}
      <div class="status-line">
        <StatusBadge label="Canceled" />
      </div>
      <p class="remediation">Test delivery was canceled.</p>
    {:else if result?.status === 'delivered'}
      <div class="status-line">
        <StatusBadge tone="success" label="Delivered" />
        <span class="mono">{result.duration_ms} ms</span>
      </div>
      <p>The destination accepted the synthetic test event.</p>
    {:else if result?.status === 'failed'}
      <div class="status-line">
        <StatusBadge tone="danger" label="Failed" />
        <span class="mono">{result.duration_ms} ms</span>
      </div>
      <p class="failure-title">{failure.title}</p>
      <p class="remediation">{failure.guidance}</p>
    {/if}
  </div>
{/snippet}

<Button
  id={triggerId}
  {variant}
  {small}
  busy={action.busy}
  disabled={disabled || action.busy}
  srContext={`to ${sinkName}`}
  onclick={show}
>
  {label}
</Button>

{#if open && presentation === 'inline'}
  <section
    bind:this={panelEl}
    class="inline-test-panel"
    aria-label={`Test delivery for ${sinkName}`}
    use:handoffFocusOnUnmount={{ target: () => document.getElementById(triggerId) }}
  >
    {@render testStatus()}
    <div class="inline-actions">
      {#if action.busy}
        <Button small variant="quiet" onclick={(event) => cancelTest(event.currentTarget)}>Cancel test</Button>
      {:else}
        <Button small variant="quiet" data-inline-dismiss onclick={close}>Dismiss</Button>
      {/if}
    </div>
  </section>
{:else if open}
  <Dialog title="Test sink delivery" description={`Sends a synthetic test event to ${sinkName}.`} onClose={close}>
    {#snippet children(dismiss)}
      {@render testStatus()}
      <div class="form-actions">
        <Button data-autofocus onclick={dismiss}>Close</Button>
        {#if action.busy}
          <Button variant="secondary" onclick={() => cancelTest()}>Cancel test</Button>
        {:else}
          <Button variant="primary" onclick={execute}>Send another test</Button>
        {/if}
      </div>
    {/snippet}
  </Dialog>
{/if}

<style>
  .inline-test-panel {
    flex: 1 0 100%;
    display: grid;
    gap: 0.5rem;
    padding: 0.75rem 0.875rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
    background: var(--surface-subtle);
    font-size: var(--text-body-sm);
    text-align: start;
  }

  .inline-actions {
    display: flex;
    justify-content: flex-end;
    gap: 0.5rem;
  }

  .test-note {
    margin: 0;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }

  .test-status {
    display: grid;
    gap: 0.375rem;
  }

  .test-status p {
    margin: 0;
  }

  .status-line {
    display: flex;
    align-items: center;
    gap: 0.75rem;
  }

  .failure-title {
    font-weight: 600;
  }

  .remediation {
    color: var(--foreground-muted);
  }

  .form-actions {
    justify-content: flex-end;
    margin-top: 1rem;
  }
</style>
