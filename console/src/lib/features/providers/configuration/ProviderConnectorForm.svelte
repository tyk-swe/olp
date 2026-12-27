<script lang="ts">
  import ProviderConnectorPicker from './ProviderConnectorPicker.svelte';
  import ExternalReferenceEditor from '#lib/features/providers/credentials/ExternalReferenceEditor.svelte';
  import Advanced from '#lib/components/Advanced.svelte';
  import { selectedChoice, type ProviderChoice } from './providerChoices';
  import ProviderProfileEditor from './ProviderProfileEditor.svelte';
  import ProviderConnectionFields from './ProviderConnectionFields.svelte';
  import PluginProfileField from './PluginProfileField.svelte';
  import ProjectScopeField from '#lib/domain/projects/ProjectScopeField.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import Button from '#lib/components/Button.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import FormRequiredLegend from '#lib/components/FormRequiredLegend.svelte';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import type { ConnectionField } from '#lib/features/providers/wizard/connectionValidation.js';
  import type { FieldIssue } from '#lib/management/http.js';
  import type { ProviderKindCapability } from '#lib/domain/providers/api.js';
  import { type ProviderDraft } from '#lib/features/providers/providerEditor.js';
  import { probeModelPrompt, requiresCredential, requiresGrant } from './providerKindSpec.js';

  let {
    draft = $bindable(),
    choices,
    manual,
    selectedSpec,
    busy,
    lockKind = false,
    errors = {},
    issues = [],
    grantEnrolled = false,
    onEdit,
    onTest,
    onSubmit
  }: {
    draft: ProviderDraft;
    choices: ProviderChoice[];
    manual: boolean;
    selectedSpec: ProviderKindCapability;
    busy: string;
    /** Set once the draft provider exists; its connector kind is immutable. */
    lockKind?: boolean;
    errors?: FieldErrors<ConnectionField>;
    /** Field issues the server reported for the last submission. */
    issues?: FieldIssue[];
    /** Set while a live grant of the plugin build the form pins backs the
     * draft, so saving skips upstream sign-in. */
    grantEnrolled?: boolean;
    onEdit?: () => void;
    onTest?: (event: MouseEvent) => void | Promise<void>;
    onSubmit: (event: SubmitEvent) => void | Promise<void>;
  } = $props();

  const choice = $derived(selectedChoice(choices, draft));
  const showEndpoint = $derived(
    Boolean(
      choice?.placeholder ||
      (!choice?.endpoint && selectedSpec.fields.some((field) => field.field === 'endpoint' && field.required))
    )
  );
  const credentialRequired = $derived(
    (draft.kind !== 'plugin' || Boolean(draft.profileId)) && requiresCredential(selectedSpec, draft.authMode)
  );
  const grantRequired = $derived(requiresGrant(selectedSpec, draft.authMode));
  const signInNext = $derived(grantRequired && !grantEnrolled);
  const probePrompt = $derived(probeModelPrompt(draft.kind));
  const plugin = $derived(draft.kind === 'plugin');
  let advancedOpened = $state(false);
</script>

<form
  class="card editor stack"
  aria-busy={Boolean(busy)}
  oninput={() => onEdit?.()}
  onchange={() => onEdit?.()}
  onsubmit={onSubmit}
  novalidate
>
  <FormRequiredLegend />
  <fieldset class="stack" disabled={Boolean(busy)}>
    <div class="form-grid">
      <ProviderConnectorPicker bind:draft {choices} {lockKind} />
      <ProviderConnectionFields bind:values={draft} spec={selectedSpec} {showEndpoint} {errors} />
      {#if choice?.placeholder && draft.endpoint === choice.endpoint}<small>
          Replace the placeholder endpoint with your server address.
        </small>{/if}
      {#if plugin}<PluginProfileField
          values={draft}
          idPrefix="provider"
          disabled={Boolean(busy)}
          {issues}
          error={errors.profileId}
        />{/if}
      {#if manual && (!plugin || draft.profileId)}
        <FormField
          label={draft.kind === 'azure_ai_search' ? 'Index name' : probePrompt.label}
          error={errors.model}
          required
        >
          {#snippet control(attributes)}<input
              {...attributes}
              bind:value={draft.model}
              placeholder={probePrompt.placeholder}
            />{/snippet}
        </FormField>
      {/if}
      {#if credentialRequired && !draft.useExternalCredential}
        <FormField
          label={draft.authMode === 'api_key'
            ? 'API key'
            : (selectedSpec.auth_modes.find((auth) => auth.mode === draft.authMode)?.label ?? 'Credential')}
          error={errors.credential}
          full
          required={!lockKind}
        >
          {#snippet control(attributes)}
            <input {...attributes} type="password" autocomplete="new-password" bind:value={draft.credential} />
          {/snippet}
        </FormField>
      {/if}
    </div>
    <Advanced
      label="Advanced settings"
      bind:opened={advancedOpened}
      defer={false}
      open={Boolean(
        errors.authMode ||
        errors.externalCredentialReference ||
        errors.credentialHeaders ||
        (!manual && errors.model) ||
        (!showEndpoint && errors.endpoint) ||
        (!plugin && errors.profileId)
      )}
    >
      <div class="form-grid">
        <ProjectScopeField id="provider-project" bind:value={draft.projectId} disabled={Boolean(busy) || lockKind} />
        <ProviderConnectionFields bind:values={draft} spec={selectedSpec} advanced {showEndpoint} {errors} />
        {#if draft.authMode === 'headers'}
          <FormField label="Credential header names" error={errors.credentialHeaders} full>
            {#snippet control(attributes)}<input
                {...attributes}
                bind:value={draft.credentialHeaders}
                placeholder="authorization, x-account-id"
              />{/snippet}
          </FormField>
        {/if}
        {#if credentialRequired}
          <CheckField label="Use an external secret reference" bind:checked={draft.useExternalCredential} />
          {#if draft.useExternalCredential}
            <ExternalReferenceEditor
              bind:value={draft.externalCredentialReference}
              error={errors.externalCredentialReference}
            />
          {/if}
        {/if}
        {#if !manual}
          <FormField label="Seed model (optional)" error={errors.model}>
            {#snippet control(attributes)}<input
                {...attributes}
                bind:value={draft.model}
                placeholder={probePrompt.placeholder}
              />{/snippet}
          </FormField>
        {/if}
      </div>
      {#if advancedOpened}
        <ProviderProfileEditor
          values={draft}
          idPrefix="provider"
          disabled={Boolean(busy)}
          error={plugin ? undefined : errors.profileId}
          onChange={() => onEdit?.()}
        />
      {/if}
    </Advanced>
  </fieldset>
  <FormActions
    sticky
    submit={signInNext ? 'Save & sign in upstream' : manual ? 'Save & continue' : 'Connect & discover models'}
    busyLabel="Connecting…"
    busy={busy === 'create'}
    disabled={Boolean(busy)}
  >
    {#if onTest && !grantRequired}
      <Button variant="secondary" busy={busy === 'test'} disabled={Boolean(busy)} onclick={onTest}>
        {busy === 'test' ? 'Testing…' : 'Test connection'}
      </Button>
    {/if}
  </FormActions>
</form>

<style>
  .editor {
    padding: var(--pad-card);
  }
</style>
