<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import { resolve } from '$app/paths';
  import type { Provider } from '#lib/domain/providers/api.js';
  import { activationReady } from '#lib/features/providers/providerReadiness.js';

  let {
    provider,
    activated = false,
    busy,
    onBack,
    onTest,
    onActivate,
    onAddAnother
  }: {
    provider: Provider | null;
    activated?: boolean;
    busy: string;
    onBack?: () => void;
    onTest: () => void | Promise<void>;
    onActivate: () => void | Promise<void>;
    onAddAnother?: () => void;
  } = $props();

  const ready = $derived(activationReady(provider));
  const disabled = $derived(Boolean(busy));
</script>

{#if activated}
  <section class="card stage stack" aria-labelledby="activated-heading">
    <h2 id="activated-heading">Now build a stable route slug.</h2>
    <p class="muted">
      {provider?.name} is eligible for new route drafts. Activation published an immutable runtime generation.
    </p>
    <div class="form-actions">
      <a class="button button-primary" href={resolve('routes/new')}> Build default route </a>
      {#if onAddAnother}<Button onclick={onAddAnother}>Add another connection</Button>{/if}
      <a class="button button-quiet" href={resolve(`providers/${provider?.id}`)}> View provider </a>
    </div>
  </section>
{:else}
  <section class="card stage stack" aria-labelledby="activation-heading">
    <h2 id="activation-heading">Activate the provider</h2>
    <p class="muted">Enable at least one model to activate this provider. Testing the connection is optional.</p>
    {#if provider && !provider.connector_ready}<p>This build has no connector for this provider.</p>{/if}
    <div class="form-actions is-sticky">
      {#if onBack}<Button variant="quiet" onclick={onBack} {disabled}>Back</Button>
      {/if}
      <Button onclick={onTest} busy={busy === 'final-probe'} {disabled}>
        {busy === 'final-probe' ? 'Testing completed draft…' : 'Test completed draft'}
      </Button>
      <Button variant="primary" onclick={onActivate} busy={busy === 'activate'} disabled={disabled || !ready}>
        {busy === 'activate' ? 'Activating…' : 'Activate provider'}
      </Button>
    </div>
  </section>
{/if}

<style>
  .stage {
    padding: var(--pad-card);
  }
</style>
