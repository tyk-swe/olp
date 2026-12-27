<script lang="ts">
  import JsonField from '#lib/components/JsonField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import Button from '#lib/components/Button.svelte';
  import { handoffFocusOnUnmount } from '#lib/a11y/focusHandoff.js';
  import { createQuery } from '@tanstack/svelte-query';
  import Advanced from '#lib/components/Advanced.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import type { ProviderEditValues } from '#lib/features/providers/providerEditor.js';
  import type { ProviderEditor } from '#lib/features/providers/providerEditor.svelte.js';
  import { getConfigurationSchemas } from './providerProfiles.js';
  import { providerKeys, providerQueries } from '#lib/domain/providers/api.js';
  import { vendorSpeaks } from './profiles.js';
  import NativeValueField from './NativeValueField.svelte';
  import NativeMapEditor from './NativeMapEditor.svelte';
  import OperationDefaultsEditor from './OperationDefaultsEditor.svelte';
  import ServingBindingsEditor from './ServingBindingsEditor.svelte';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import type { ConnectionField } from '../wizard/connectionValidation';
  import NetworkCredentialsEditor from '#lib/features/providers/credentials/NetworkCredentialsEditor.svelte';
  import ProviderHealthPolicyEditor from './ProviderHealthPolicyEditor.svelte';
  let {
    values,
    idPrefix,
    disabled = false,
    editor,
    error,
    errors = {},
    onChange
  }: {
    values: ProviderEditValues;
    idPrefix: string;
    disabled?: boolean;
    editor?: ProviderEditor;
    error?: string;
    errors?: FieldErrors<ConnectionField>;
    onChange: () => void;
  } = $props();
  const profiles = createQuery(providerQueries.profiles);
  const schemas = createQuery(() => ({
    queryKey: providerKeys.configurationSchemas(),
    queryFn: ({ signal }) => getConfigurationSchemas(signal),
    staleTime: Infinity
  }));
  const draft = $derived(values.document);
  const kind = $derived(draft.text(['kind']));
  // A plugin provider's profile is pinned by its plugin profile field.
  const plugin = $derived(kind === 'plugin');
  const vendors = createQuery(providerQueries.vendors);
  // Profiles in a generation dialect the vendor's contract does not document
  // are refused for it, so they are not offered.
  const vendorDialects = $derived(
    vendors.data?.find((vendor) => vendor.id === draft.text(['options', 'vendor_id']))?.dialects
  );
  const compatible = $derived(
    profiles.data?.filter((profile) => profile.kind === kind && vendorSpeaks(profile, vendorDialects)) ?? []
  );
  const selected = $derived(
    compatible.find((profile) => profile.id === values.profileId && profile.revision === values.profileRevision)
  );
  const hasHealthError = $derived(
    Boolean(
      errors.healthFailureThreshold ||
      errors.healthFailureWindowSeconds ||
      errors.healthCircuitOpenSeconds ||
      errors.healthRateLimitCooldownSeconds ||
      errors.healthMaxCooldownSeconds ||
      errors.healthCredentialCooldownSeconds
    )
  );
  const hasHealthOverride = $derived(draft.at(['options', 'health_policy']) !== undefined);
  const editDisabled = $derived(disabled || !draft.fieldsAvailable);
  let networkGridEl = $state<HTMLDivElement>();
  const networkFields = $derived(
    Object.entries(schemas.data?.ProviderNetworkOptions?.properties ?? {}).filter(([name]) => name !== 'credential_id')
  );
  function chooseProfile(value: string) {
    const profile = compatible.find((profile) => `${profile.id}@${profile.revision}` === value);
    draft.set(['profile_id'], profile?.id);
    draft.set(['profile_revision'], profile?.revision);
    onChange();
  }
  function fieldLabel(name: string) {
    return name
      .replace(/_ms$/, ' (ms)')
      .replace(/_url$/, ' URL')
      .replace(/_pem$/, ' PEM')
      .replaceAll('_', ' ')
      .replace(/^./, (letter) => letter.toUpperCase());
  }
  function schemaMap(names: string[]) {
    return Object.fromEntries(names.map((name) => [name, { type: 'string' }]));
  }
</script>

<div class="profile-editor stack">
  {#if !plugin && compatible.length > 1}<SelectField
      id={`${idPrefix}-profile`}
      label="API profile"
      value={values.profileId ? `${values.profileId}@${values.profileRevision}` : ''}
      onchange={(event) => chooseProfile(event.currentTarget.value)}
      disabled={editDisabled || profiles.isPending || profiles.isError}
      {error}
    >
      <option value="" disabled>Select an API profile</option>
      {#if values.profileId && !selected}<option value={`${values.profileId}@${values.profileRevision}`}>
          {values.profileId} · revision {values.profileRevision}
        </option>{/if}
      {#each compatible as profile (`${profile.id}@${profile.revision}`)}<option
          value={`${profile.id}@${profile.revision}`}
        >
          {profile.label} · revision {profile.revision}
        </option>{/each}
    </SelectField>{:else if error && !plugin}<FormErrorSummary message={error} />{/if}
  {#if profiles.isError || schemas.isError}
    <Callout tone="danger">
      Configuration metadata is unavailable. Existing JSON is retained.
      {#snippet actions()}<Button
          small
          onclick={() => {
            profiles.refetch();
            schemas.refetch();
          }}
        >
          Retry metadata
        </Button>{/snippet}
    </Callout>
  {/if}
  {#if selected}<p class="profile-summary">
      <strong>{selected.label}</strong><span>
        {selected.hosting} · {selected.dialect} · API {selected.dialect_revision}
      </span>
    </p>{/if}
  {#if selected}
    <Advanced label="Semantic headers and query settings">
      <NativeMapEditor
        {draft}
        path={['options', 'semantic_headers']}
        title="Semantic headers"
        idPrefix={`${idPrefix}-headers`}
        fields={schemaMap(selected.semantic_headers)}
        native={false}
        disabled={editDisabled}
        {onChange}
      />
      <NativeMapEditor
        {draft}
        path={['options', 'query_settings']}
        title="Query settings"
        idPrefix={`${idPrefix}-query`}
        fields={schemaMap(selected.query_settings)}
        native={false}
        disabled={editDisabled}
        {onChange}
      />
    </Advanced>
    <Advanced label="Operation defaults">
      <OperationDefaultsEditor
        {draft}
        profile={selected}
        path={['options', 'operation_defaults']}
        idPrefix={`${idPrefix}-defaults`}
        disabled={editDisabled}
        {onChange}
      />
    </Advanced>
    <Advanced label="Serving bindings">
      <ServingBindingsEditor
        {draft}
        profile={selected}
        schema={schemas.data?.ProviderServingBinding ?? {}}
        idPrefix={`${idPrefix}-bindings`}
        disabled={editDisabled}
        {onChange}
      />
    </Advanced>
  {/if}
  <Advanced label="Health and failover" defer open={hasHealthError || hasHealthOverride}>
    <ProviderHealthPolicyEditor {draft} {idPrefix} disabled={editDisabled} {errors} {onChange} />
  </Advanced>
  <Advanced label="Network connection" defer>
    <div class="form-grid" bind:this={networkGridEl}>
      {#each networkFields as [name, definition] (name)}<NativeValueField
          {draft}
          path={['options', 'network', name]}
          label={fieldLabel(name)}
          id={`${idPrefix}-network-${name}`}
          schema={definition}
          disabled={editDisabled}
          {onChange}
        />{/each}
    </div>
    {#if editor}<NetworkCredentialsEditor {editor} {draft} disabled={editDisabled} {onChange} />{:else}<p class="muted">
        Save the connection before adding encrypted proxy or client-certificate credentials.
      </p>{/if}
    {#if draft.at(['options', 'network']) !== undefined}
      <div
        class="network-override-action"
        use:handoffFocusOnUnmount={{
          container: () => networkGridEl?.closest('.advanced'),
          target: ['input, select, textarea, button', 'summary']
        }}
      >
        <Button
          disabled={editDisabled}
          onclick={() => {
            draft.set(['options', 'network'], undefined);
            onChange();
          }}
        >
          Remove connection overrides
        </Button>
      </div>
    {/if}
  </Advanced>
  <Advanced label="Advanced configuration JSON">
    <JsonField
      label="Native configuration JSON"
      rootType="object"
      template={'{\n  "options": {}\n}'}
      value={draft.source}
      onValueChange={(next) => {
        draft.source = next;
        onChange();
      }}
      rows={18}
      {disabled}
      error={draft.issue ? `${draft.issue} Correct the draft before saving.` : undefined}
    />
  </Advanced>
</div>

<style>
  .profile-editor {
    margin-top: 1.25rem;
  }

  .profile-summary {
    display: grid;
    gap: 0.25rem;
    padding: 0.75rem 1rem;
    border-radius: var(--radius-field);
    background: var(--surface-subtle);
  }

  .profile-summary span {
    color: var(--foreground-muted);
  }

  .network-override-action,
  .profile-editor :global(.advanced .content > .button) {
    justify-self: start;
  }
</style>
