<script lang="ts">
  import { onMount } from 'svelte';
  import { readResult } from '#lib/editing/result.js';
  import { errorMessage } from '#lib/management/http.js';
  import { getSetupStatus } from '#lib/features/identity/setup/api.js';
  import OwnerSetup from '#lib/features/identity/setup/OwnerSetup.svelte';
  import SetupFrame from '#lib/shell/SetupFrame.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';

  let { onDone }: { onDone: () => void } = $props();

  let setupView = $state<'checking' | 'ready' | 'no-token' | 'error'>(
    'checking'
  );
  let message = $state('');
  let activeController: AbortController | undefined;

  async function checkStatus() {
    activeController?.abort();
    const controller = new AbortController();
    activeController = controller;
    setupView = 'checking';
    message = '';
    const result = await readResult(() => getSetupStatus(controller.signal));
    if (controller.signal.aborted) return;
    if (!result.ok) {
      message = errorMessage(
        result.error,
        'The setup status could not be loaded.'
      );
      setupView = 'error';
      return;
    }
    if (!result.value.setup_required) {
      onDone();
      return;
    }
    setupView = result.value.bootstrap_token_configured ? 'ready' : 'no-token';
  }

  onMount(() => {
    void checkStatus();
    return () => activeController?.abort();
  });
</script>

<SetupFrame>
  {#if setupView === 'checking'}
    <PageHeader title="Checking this installation" />
    <Skeleton label="Checking whether first-run setup is required…" rows={3} />
  {:else if setupView === 'error'}
    <div role="alert">
      <PageHeader title="Setup is not reachable" description={message} />
      <button class="button button-primary" type="button" onclick={checkStatus}>
        Try again
      </button>
    </div>
  {:else if setupView === 'no-token'}
    <div role="alert">
      <PageHeader title="No setup token on the server" />
      <p>
        The owner account can only be created with the server's one-time setup
        token, and this server has none it can read. Mount one at
        <code>OLP_BOOTSTRAP_TOKEN_FILE</code>, or restart with Docker Compose,
        which generates it on first start.
      </p>
      <button class="button button-primary" type="button" onclick={checkStatus}>
        Check again
      </button>
    </div>
  {:else}
    <OwnerSetup onComplete={onDone} />
  {/if}
</SetupFrame>

<style>
  p {
    margin: 0 0 1.5rem;
    color: var(--foreground-muted);
    overflow-wrap: anywhere;
  }
</style>
