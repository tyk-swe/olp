<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import type { PlaygroundState } from './playgroundState.svelte';

  let { playground }: { playground: PlaygroundState } = $props();

  function handleSeedKeydown(event: KeyboardEvent) {
    if (event.key !== 'Enter' || event.isComposing) return;
    event.preventDefault();
    if (!playground.simulation.isPending) void playground.explain();
  }

  function chooseDialect(value: string) {
    if (playground.plan.inspection.registeredNative) playground.nativeDialect = value;
    else playground.inspectDialect = value;
  }
</script>

<details class="dry-run" bind:open={playground.dryRunOpen}>
  <summary>Inspect effective plan without running</summary>
  <p class="section-help">
    Shows current target eligibility and, in Advanced mode, the native request the interaction planner would prepare.
    Basic mode checks target eligibility only. No provider inference, job, or tool is started, and nothing is billed.
  </p>
  {#if playground.composer === 'advanced'}
    <SelectField
      label="Native request dialect"
      value={playground.plan.inspection.dialect ?? ''}
      placeholder="Default for operation and surface"
      hint="The request JSON above must name this route when its native dialect carries a model field."
      options={playground.plan.inspection.dialects.map((dialect) => ({ value: dialect, label: dialect }))}
      onchange={(event) => chooseDialect(event.currentTarget.value)}
    />
  {/if}
  <div class="form-grid">
    <SelectField
      label="Evaluate as API key"
      bind:value={playground.simulateKeyId}
      placeholder="No API key authority"
      hint="Applies that key's route allowlist and scopes to the explanation."
      options={(playground.apiKeys.data ?? [])
        .filter((key) => !key.revoked_at)
        .map((key) => ({ value: key.id, label: key.name }))}
    />
    <InputField
      label="Seed"
      bind:value={playground.simulateSeed}
      autocomplete="off"
      maxlength={256}
      placeholder="Any stable value"
      hint="Fixes weighted tie-breaks so the order is reproducible."
      onkeydown={handleSeedKeydown}
    />
  </div>
  {#if playground.simulationError}<p class="field-error" role="alert">
      {playground.simulationError}
    </p>{/if}
  <Button busy={playground.simulation.isPending} onclick={playground.explain}>
    {playground.simulation.isPending ? 'Inspecting…' : 'Inspect plan'}
  </Button>
</details>

<style>
  .dry-run {
    padding-top: 0.75rem;
    border-top: 1px solid var(--border-hairline);
  }
  .dry-run > * + * {
    margin-top: var(--space);
  }
  summary {
    cursor: pointer;
    font-weight: 500;
  }
</style>
