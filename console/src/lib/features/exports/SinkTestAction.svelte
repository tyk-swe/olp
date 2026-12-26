<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import Dialog from '#lib/components/Dialog.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { errorMessage } from '#lib/management/http.js';

  export type TestDeliveryResult = { status: 'delivered' | 'failed'; duration_ms: number; error_code?: string };

  let {
    sinkName,
    runTest,
    label = 'Send test',
    variant = 'quiet',
    small = true,
    disabled = false,
    note = ''
  }: {
    sinkName: string;
    runTest: () => Promise<TestDeliveryResult>;
    label?: string;
    variant?: 'primary' | 'secondary' | 'quiet' | 'danger';
    small?: boolean;
    disabled?: boolean;
    note?: string;
  } = $props();

  const remediationHints: Record<string, string> = {
    endpoint: 'Verify the destination URL and confirm it is permitted by the installation egress policy.',
    credential: 'Check that the configured credential fields or signing secret are valid and complete.',
    timeout: 'The destination did not respond within 15 seconds. Check network latency or firewall rules.',
    network: 'Could not connect to the destination. Verify DNS resolution, TLS certificates, and reachability.',
    status: 'The destination returned a non-2xx HTTP status. Check authentication headers, path, and intake quotas.',
    otlp_response: 'The OTLP endpoint returned an unreadable protobuf response. Verify the /v1/logs OTLP URL.',
    otlp_rejected: 'The OTLP collector rejected the test log record. Check collector schema and ingestion rules.',
    authentication: 'Cloud storage authentication failed. Verify the configured credentials or workload identity.',
    unmapped: 'The sink could not map the synthetic test record. Check sink settings and project mappings.'
  };

  const action = useAction();
  let open = $state(false);
  let result = $state.raw<TestDeliveryResult | null>(null);

  function execute() {
    if (action.busy) return;
    result = null;
    void action.run(
      runTest,
      (value) => {
        result = value;
      },
      { key: 'test', failure: (cause) => errorMessage(cause, 'The test delivery could not be completed.') }
    );
  }

  function show() {
    open = true;
    execute();
  }

  function close() {
    if (action.busy) return;
    open = false;
  }

  const hint = $derived(result?.error_code ? (remediationHints[result.error_code] ?? '') : '');
</script>

<Button
  {variant}
  {small}
  busy={action.busy}
  disabled={disabled || action.busy}
  srContext={`to ${sinkName}`}
  onclick={show}
>
  {label}
</Button>

{#if open}
  <Dialog
    title="Test sink delivery"
    description={`Sends a synthetic test event to ${sinkName}.`}
    busy={action.busy}
    onClose={close}
  >
    {#snippet children(dismiss)}
      {#if note}<p class="test-note">{note}</p>{/if}
      {#if action.error}<Callout tone="danger">{action.error}</Callout>{/if}
      <div class="test-status" role="status">
        {#if action.busy}
          <p>Sending test event…</p>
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
          {#if result.error_code}
            <p>Error code: <code>{result.error_code}</code></p>
          {/if}
          {#if hint}
            <p class="remediation">{hint}</p>
          {/if}
        {/if}
      </div>
      <div class="form-actions">
        <Button data-autofocus disabled={action.busy} onclick={dismiss}>Close</Button>
        <Button variant="primary" busy={action.busy} disabled={action.busy} onclick={execute}>Send another test</Button>
      </div>
    {/snippet}
  </Dialog>
{/if}

<style>
  .test-note {
    margin-bottom: 0.75rem;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }

  .test-status {
    display: grid;
    gap: 0.5rem;
  }

  .status-line {
    display: flex;
    align-items: center;
    gap: 0.75rem;
  }

  .remediation {
    color: var(--foreground-muted);
  }

  .form-actions {
    justify-content: flex-end;
    margin-top: 1rem;
  }
</style>
