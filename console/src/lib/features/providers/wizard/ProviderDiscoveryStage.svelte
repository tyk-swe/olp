<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import { createQuery } from '@tanstack/svelte-query';
  import Advanced from '#lib/components/Advanced.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import { focusFormError } from '#lib/editing/focusError.js';
  import type { ProviderProbe } from '#lib/features/providers/providers.js';
  import type { Provider } from '#lib/domain/providers/api.js';
  import { declaresModels } from '#lib/features/providers/configuration/profiles.js';
  import { probeSummary } from '#lib/features/providers/providerReadiness.js';
  import { providerQueries } from '#lib/domain/providers/queries.js';

  let {
    provider,
    probe,
    manualModelNames = $bindable(),
    error,
    busy,
    needsInventoryRefresh,
    onDiscover,
    onDeclareModels
  }: {
    provider: Provider | null;
    probe: ProviderProbe | null;
    manualModelNames: string;
    error?: string;
    busy: string;
    needsInventoryRefresh: boolean;
    onDiscover: () => void | Promise<void>;
    onDeclareModels: () => void | Promise<void>;
  } = $props();

  let stage = $state<HTMLElement>();
  const disabled = $derived(Boolean(busy) || needsInventoryRefresh);
  const profiles = createQuery(providerQueries.profiles);
  // A plugin profile without model discovery has no upstream model list: the
  // operator declares models and each is certified.
  const declared = $derived(provider ? declaresModels(provider.configuration, profiles.data) : false);
  async function declare() {
    await onDeclareModels();
    if (stage) await focusFormError(stage);
  }
</script>

{#snippet declaration()}
  <TextareaField
    label="Upstream model identifiers"
    {error}
    class="mono"
    bind:value={manualModelNames}
    placeholder="model-a&#10;model-b"
  />
  <Button onclick={declare} busy={busy === 'declare-models'} {disabled}>
    {busy === 'declare-models' ? 'Adding…' : 'Add identifiers for review'}
  </Button>
{/snippet}

{#snippet probed()}
  {#if probe}<p class="success-line">
      <NavIcon name="check" size={16} />
      <span>
        <span class="sr-only">Probe passed.</span>
        {probeSummary(probe)}
      </span>
    </p>{/if}
{/snippet}

<section class="card stage stack" aria-labelledby="discovery-heading" bind:this={stage}>
  {#if declared}
    <h2 id="discovery-heading">Declare upstream models</h2>
    {@render probed()}
    <p>
      This plugin profile declares no upstream model list. The probe model is already declared, so add any other model
      identifiers here. Each model is certified individually before it can serve.
    </p>
    <div class="declaration">{@render declaration()}</div>
  {:else}
    <h2 id="discovery-heading">Discover upstream models</h2>
    {@render probed()}
    <p>
      The connector calls the upstream model-list API with the stored identity. Discovered models stay disabled until
      their capabilities are certified and reviewed.
    </p>
    {#if needsInventoryRefresh}<p>
        Discovery finished. Retry the model inventory below before discovering or adding models.
      </p>{/if}
    <Button variant="primary" onclick={onDiscover} busy={busy === 'discover'} {disabled}>
      {busy === 'discover' ? 'Discovering…' : 'Discover upstream models'}
    </Button>
    {#if provider?.configuration.kind === 'openai_compatible'}
      <Advanced label="Endpoint has no model-list API?">
        <p>
          Declare identifiers manually. They stay disabled, with no capabilities, until you complete the same review.
        </p>
        <div class="declaration">{@render declaration()}</div>
      </Advanced>
    {/if}
  {/if}
</section>

<style>
  .stage {
    justify-items: start;
    padding: var(--pad-card);
  }

  .stage > :global(.advanced) {
    justify-self: stretch;
  }

  p {
    color: var(--foreground-muted);
  }

  .success-line {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    color: var(--success);
    font-weight: 500;
  }

  .declaration {
    display: grid;
    justify-self: stretch;
    justify-items: start;
    gap: 0.75rem;
  }

  .declaration > :global(.form-field) {
    justify-self: stretch;
  }
</style>
