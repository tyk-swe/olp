<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import Advanced from '#lib/components/Advanced.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import { focusFormError } from '#lib/editing/focusError.js';
  import type { ProviderProbe } from '#lib/features/providers/providers.js';
  import type { Provider } from '#lib/domain/providers/api.js';
  import { declaresModels } from '#lib/features/providers/profiles.js';
  import { listProviderProfiles } from '#lib/features/providers/providerProfiles.js';
  import { probeSummary } from '#lib/features/providers/providerReadiness.js';
  import { providerKeys } from '#lib/domain/providers/providerKeys.js';

  let {
    provider,
    probe,
    manualModelNames = $bindable(),
    error,
    busy,
    onDiscover,
    onDeclareModels
  }: {
    provider: Provider | null;
    probe: ProviderProbe | null;
    manualModelNames: string;
    error?: string;
    busy: string;
    onDiscover: () => void | Promise<void>;
    onDeclareModels: () => void | Promise<void>;
  } = $props();

  let stage = $state<HTMLElement>();
  const disabled = $derived(Boolean(busy));
  const profiles = createQuery(() => ({
    queryKey: providerKeys.profiles(),
    queryFn: ({ signal }) => listProviderProfiles(signal)
  }));
  // A plugin profile without model discovery has no upstream model list: the
  // operator declares models and each is certified.
  const declared = $derived(
    provider ? declaresModels(provider.configuration, profiles.data) : false
  );
  async function declare() {
    await onDeclareModels();
    if (stage) await focusFormError(stage);
  }
</script>

{#snippet declaration()}
  <FormField label="Upstream model identifiers" {error}>
    {#snippet control(attributes)}
      <textarea
        {...attributes}
        class="mono"
        bind:value={manualModelNames}
        placeholder="model-a&#10;model-b"></textarea>
    {/snippet}
  </FormField>
  <button
    class="button button-secondary"
    type="button"
    onclick={declare}
    aria-busy={busy === 'declare-models'}
    {disabled}
  >
    {busy === 'declare-models' ? 'Adding…' : 'Add identifiers for review'}
  </button>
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

<section
  class="card stage"
  aria-labelledby="discovery-heading"
  bind:this={stage}
>
  {#if declared}
    <h2 id="discovery-heading">Declare upstream models</h2>
    {@render probed()}
    <p>
      This plugin profile declares no upstream model list. The probe model is
      already declared, so add any other model identifiers here. Each model is
      certified individually before it can serve.
    </p>
    <div class="declaration">{@render declaration()}</div>
  {:else}
    <h2 id="discovery-heading">Discover upstream models</h2>
    {@render probed()}
    <p>
      The connector calls the upstream model-list API with the stored identity.
      Discovered models stay disabled until their capabilities are certified and
      reviewed.
    </p>
    <button
      class="button button-primary"
      type="button"
      onclick={onDiscover}
      aria-busy={busy === 'discover'}
      {disabled}
    >
      {busy === 'discover' ? 'Discovering…' : 'Discover upstream models'}
    </button>
    {#if provider?.configuration.kind === 'openai_compatible'}
      <Advanced label="Endpoint has no model-list API?">
        <p>
          Declare identifiers manually. They stay disabled, with no
          capabilities, until you complete the same review.
        </p>
        <div class="declaration">{@render declaration()}</div>
      </Advanced>
    {/if}
  {/if}
</section>

<style>
  .stage {
    display: grid;
    justify-items: start;
    gap: var(--space);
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
