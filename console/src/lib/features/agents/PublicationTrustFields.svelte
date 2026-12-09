<script lang="ts">
  import CheckField from '#lib/components/CheckField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import type { PublicationForm } from './form.js';

  let {
    form = $bindable(),
    canTrust,
    credential = $bindable(),
    removeCredential = $bindable(),
    entraClientSecret = $bindable()
  }: {
    form: PublicationForm;
    canTrust: boolean | undefined;
    credential: string;
    removeCredential: boolean;
    entraClientSecret: string;
  } = $props();

  const protocolLabels: Record<PublicationForm['protocol'], string> = { 'a2a-1.0.0': 'A2A 1.0.0' };
</script>

<div class="form-grid">
  <SelectField label="Protocol contract" options={protocolLabels} bind:value={form.protocol} />
  <InputField label="Approved endpoint" type="url" required disabled={!canTrust} bind:value={form.endpoint} />
  <InputField label="Reviewed agent-card SHA-256" full required disabled={!canTrust} bind:value={form.cardDigest} />
  <InputField label="Pricing revision UUID" required bind:value={form.pricingRevision} />
  <InputField label="Finite maximum cost" required bind:value={form.maxCost} />
  <InputField
    label="Price per message"
    inputmode="decimal"
    hint="Leave blank to disable sending, or enter 0 for free messages."
    bind:value={form.messagePrice}
  />
  <InputField
    label="Declared maximum remote work duration in seconds"
    inputmode="numeric"
    pattern="[0-9]+"
    hint="The agent must enforce this bound itself. Budgeted calls require it."
    bind:value={form.remoteWorkBoundSeconds}
  />
  <InputField
    label="Maximum task continuations"
    inputmode="numeric"
    pattern="[0-9]+"
    placeholder="32"
    hint="Limited to 128."
    bind:value={form.maxTaskContinuations}
  />
  <InputField
    label="Task deadline in seconds"
    inputmode="numeric"
    pattern="[0-9]+"
    placeholder="600"
    hint="Limited to 3600 seconds."
    bind:value={form.taskDeadlineSeconds}
  />
  <TextareaField label="Pinned toolset revision UUIDs" full bind:value={form.toolsetRevisions} />
  <TextareaField label="Pinned route revision UUIDs" full bind:value={form.routeRevisions} />
  <InputField
    label="Replacement bearer credential"
    full
    type="password"
    autocomplete="new-password"
    disabled={!canTrust || form.oauthEnabled}
    bind:value={credential}
  />
</div>
<CheckField label="Remove credential" disabled={!canTrust || form.oauthEnabled} bind:checked={removeCredential} />
<fieldset class="stack" disabled={!canTrust}>
  <legend>Personal OAuth authorization</legend>
  <CheckField label="Use OAuth grants" bind:checked={form.oauthEnabled} />
  {#if form.oauthEnabled}
    <p class="section-help">
      OAuth replaces any saved bearer credential. Publishing needs a publicly readable agent card for publication and
      discovery. Task requests use the caller's grant.
    </p>
    <CheckField label="Use Entra on-behalf-of" bind:checked={form.oauthEntra} />
    <div class="form-grid">
      {#if form.oauthEntra}
        <InputField label="Workload issuer" full type="url" required bind:value={form.oauthEntraIssuer} />
        <InputField
          label="Replacement Entra client secret"
          full
          type="password"
          autocomplete="new-password"
          hint="Supply it when enabling Entra or changing its issuer, client ID, or token endpoint."
          bind:value={entraClientSecret}
        />
      {/if}
      <InputField label="Client ID" required bind:value={form.oauthClientID} />
      <InputField label="Audience" required bind:value={form.oauthAudience} />
      <InputField label="Scopes" full required bind:value={form.oauthScopes} />
      {#if !form.oauthEntra}
        <InputField label="Authorization endpoint" type="url" required bind:value={form.oauthAuthorizationEndpoint} />
      {/if}
      <InputField label="Token endpoint" type="url" required bind:value={form.oauthTokenEndpoint} />
      {#if !form.oauthEntra}
        <InputField label="Device authorization endpoint" type="url" bind:value={form.oauthDeviceEndpoint} />
      {/if}
    </div>
    <p class="section-help">
      To change the agent endpoint, remove OAuth and publish the new endpoint and card first. Then configure OAuth
      again.
    </p>
  {/if}
</fieldset>
<p class="section-help">
  Destination, card, and credential trust changes require installation access. Existing credentials are never displayed.
</p>

<style>
  legend {
    margin-bottom: 0.75rem;
    font-weight: 600;
  }
</style>
