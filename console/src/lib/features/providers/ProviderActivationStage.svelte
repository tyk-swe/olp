<script lang="ts">
  import { resolve } from '$app/paths';
  import type { Provider } from '#lib/domain/providers/api.js';
  import ActivationChecklist from './ActivationChecklist.svelte';
  import {
    activationReady,
    capabilitiesCertified,
    probeReady
  } from '#lib/features/providers/providerReadiness.js';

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

  const certified = $derived(capabilitiesCertified(provider));
  const tested = $derived(probeReady(provider));
  const ready = $derived(activationReady(provider));
  const disabled = $derived(Boolean(busy));
</script>

{#if activated}
  <section class="card stage" aria-labelledby="activated-heading">
    <h2 id="activated-heading">Now build a stable route slug.</h2>
    <p>
      {provider?.name} is eligible for new route drafts. Activation published an immutable
      runtime generation.
    </p>
    <div class="form-actions">
      <a class="button button-primary" href={resolve('routes/new')}>
        Build default route
      </a>
      {#if onAddAnother}<button
          class="button button-secondary"
          type="button"
          onclick={onAddAnother}
        >
          Add another connection
        </button>{/if}
      <a
        class="button button-quiet"
        href={resolve(`providers/${provider?.id}`)}
      >
        View provider
      </a>
    </div>
  </section>
{:else}
  <section class="card stage" aria-labelledby="activation-heading">
    <h2 id="activation-heading">Activate the provider</h2>
    <p>
      Activation publishes an immutable runtime generation. Both requirements
      must hold for this exact draft.
    </p>
    <ActivationChecklist
      items={[
        {
          label: 'Every enabled capability is server-certified',
          done: certified
        },
        {
          label: 'Completed draft passed an ETag-bound connection test',
          done: tested
        }
      ]}
    />
    {#if !ready}
      <p class="audit-note">
        Activation stays disabled until every tuple has server-owned
        certification and the completed draft passes a fresh connection test.
        Any change to configuration, credentials, discovery or capabilities
        invalidates that evidence.
      </p>
    {/if}
    <div class="form-actions is-sticky">
      {#if onBack}<button
          class="button button-quiet"
          type="button"
          onclick={onBack}
          {disabled}
        >
          Back
        </button>
      {/if}
      <button
        class="button button-secondary"
        type="button"
        onclick={onTest}
        aria-busy={busy === 'final-probe'}
        disabled={disabled || !certified}
      >
        {busy === 'final-probe'
          ? 'Testing completed draft…'
          : 'Test completed draft'}
      </button>
      <button
        class="button button-primary"
        type="button"
        onclick={onActivate}
        aria-busy={busy === 'activate'}
        disabled={disabled || !ready}
      >
        {busy === 'activate' ? 'Activating…' : 'Activate provider'}
      </button>
    </div>
  </section>
{/if}

<style>
  .stage {
    display: grid;
    gap: var(--space);
    padding: var(--pad-card);
  }

  .stage > p {
    color: var(--foreground-muted);
  }

  .audit-note {
    font-size: var(--text-body-sm);
  }
</style>
