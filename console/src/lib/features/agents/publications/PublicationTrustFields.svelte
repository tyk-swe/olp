<script lang="ts">
  import CheckField from '#lib/components/CheckField.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import FormRequiredLegend from '#lib/components/FormRequiredLegend.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { FIELDS } from '#lib/copy/glossary.js';
  import { pricingRevisionOptions, routeRevisionOptions, toolsetRevisionOptions } from '#lib/domain/options.js';
  import type { PublicationForm } from './form.js';

  let {
    form = $bindable(),
    canTrust,
    showRequiredLegend = true,
    credential = $bindable(),
    removeCredential = $bindable(),
    entraClientSecret = $bindable()
  }: {
    form: PublicationForm;
    canTrust: boolean | undefined;
    showRequiredLegend?: boolean;
    credential: string;
    removeCredential: boolean;
    entraClientSecret: string;
  } = $props();

  const protocolLabels: Record<PublicationForm['protocol'], string> = { 'a2a-1.0.0': 'A2A 1.0.0' };
</script>

{#if showRequiredLegend}
  <FormRequiredLegend />
{/if}
<div class="form-grid">
  <SelectField label="Protocol contract" options={protocolLabels} bind:value={form.protocol} />
  <InputField label="Approved endpoint" type="url" required disabled={!canTrust} bind:value={form.endpoint} />
  <InputField
    label={FIELDS.agentCardHash.label}
    hint={FIELDS.agentCardHash.hint}
    full
    required
    disabled={!canTrust}
    bind:value={form.cardDigest}
  />
  <FormField label={FIELDS.pricingRevisionId.label} hint={FIELDS.pricingRevisionId.hint} required>
    {#snippet control(attributes)}
      <EntityPicker
        {...attributes}
        source={pricingRevisionOptions}
        emptyLabel="Choose a pricing revision"
        bind:value={form.pricingRevision}
      />
    {/snippet}
  </FormField>
  <InputField label="Finite maximum cost" required bind:value={form.maxCost} />
  <InputField
    label="Price per message"
    inputmode="decimal"
    hint="Blank disables sending; 0 = free."
    bind:value={form.messagePrice}
  />
  <InputField
    label="Declared maximum remote work duration in seconds"
    inputmode="numeric"
    hint="Required for budgeted calls. The agent must enforce this limit."
    bind:value={form.remoteWorkBoundSeconds}
  />
  <InputField
    label="Maximum task continuations"
    inputmode="numeric"
    placeholder="32"
    hint="Max 128."
    bind:value={form.maxTaskContinuations}
  />
  <InputField
    label="Task deadline in seconds"
    inputmode="numeric"
    placeholder="600"
    hint="Max 3600s."
    bind:value={form.taskDeadlineSeconds}
  />
  <FormField label="Pinned toolset revisions" full>
    {#snippet control(attributes)}
      <EntityPicker
        {...attributes}
        multiple
        delimiter="newline"
        source={toolsetRevisionOptions}
        emptyLabel="Choose published toolset revisions"
        bind:value={form.toolsetRevisions}
      />
    {/snippet}
  </FormField>
  <FormField label="Pinned route revisions" full>
    {#snippet control(attributes)}
      <EntityPicker
        {...attributes}
        multiple
        delimiter="newline"
        source={routeRevisionOptions}
        emptyLabel="Choose route revisions"
        bind:value={form.routeRevisions}
      />
    {/snippet}
  </FormField>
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
    <p class="section-help">OAuth replaces any saved bearer credential.</p>
    <CheckField label="Use Entra on-behalf-of" bind:checked={form.oauthEntra} />
    <div class="form-grid">
      {#if form.oauthEntra}
        <InputField label="Workload issuer" full type="url" required bind:value={form.oauthEntraIssuer} />
        <InputField
          label="Replacement Entra client secret"
          full
          type="password"
          autocomplete="new-password"
          hint="Required when enabling or changing Entra."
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
    <p class="section-help">Remove OAuth before changing the agent endpoint.</p>
  {/if}
</fieldset>
