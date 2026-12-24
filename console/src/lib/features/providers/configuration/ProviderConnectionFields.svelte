<script lang="ts" generics="Values extends ProviderEditValues">
  import { createQuery } from '@tanstack/svelte-query';
  import FormField from '#lib/components/FormField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import type { ConnectionField } from '#lib/features/providers/wizard/connectionValidation.js';
  import { providerQueries, type ProviderKindCapability } from '#lib/domain/providers/api.js';
  import type { components } from '#lib/management/schema.js';
  import { nativeObject, type NativeValue } from '#lib/nativeJson.js';
  import type { ProviderEditValues } from '#lib/features/providers/providerEditor.js';
  import {
    authOptionsFor,
    hasApiVersion,
    hasCloudProject,
    hasCloudRegion,
    hasDeployment,
    showsEndpoint
  } from './providerKindSpec.js';

  let {
    values = $bindable(),
    spec,
    disabled = false,
    advanced = false,
    showEndpoint = true,

    errors = {},
    onChange
  }: {
    values: Values;
    spec: ProviderKindCapability;
    disabled?: boolean;
    advanced?: boolean;
    showEndpoint?: boolean;

    errors?: FieldErrors<ConnectionField>;
    onChange?: () => void;
  } = $props();
  const credentialSourceLabels: Record<
    NonNullable<components['schemas']['ProviderConfiguration']['credential_source']>,
    string
  > = { operator: 'Operator-held credentials', caller: 'Caller supplies each request' };
  const callerAuthModes: readonly string[] = [
    'api_key',
    'headers',
    'static'
  ] satisfies components['schemas']['ProviderAuthMode'][];
  const callerCredentialDisabled = $derived(spec.kind === 'plugin' || !callerAuthModes.includes(values.authMode));
  const credentialSourceOptions = $derived([
    { value: 'operator', label: credentialSourceLabels.operator, disabled: false },
    { value: 'caller', label: credentialSourceLabels.caller, disabled: callerCredentialDisabled }
  ]);
  const profiles = createQuery(() => ({ ...providerQueries.profiles(), enabled: Boolean(values.profileId) }));
  const profile = $derived(
    profiles.data?.find((profile) => profile.id === values.profileId && profile.revision === values.profileRevision)
  );
  const v1 = $derived(profile?.hosting === 'azure-v1');
  const authOptions = $derived(
    authOptionsFor(spec).filter(([mode]) => !profile || profile.authentication.includes(mode))
  );
  const fieldsDisabled = $derived(disabled || !values.document.fieldsAvailable);
  const batchStorageProfile = $derived(
    values.profileId === 'vertex-batch-prediction' || values.profileId === 'bedrock-batch-inference'
  );
  const batchStorageValue = (field: string) => values.document.text(['batch_storage', field]) ?? '';
  function setBatchStorageValue(field: string, value: string) {
    const current = values.document.at(['batch_storage']);
    const storage: Record<string, NativeValue> = nativeObject(current) ? { ...current } : {};
    storage[field] = value;
    values.document.set(['batch_storage'], storage);
    onChange?.();
  }
  const batchStoragePlaceholder = (field: 'input' | 'output') =>
    values.profileId === 'vertex-batch-prediction' ? `gs://bucket/${field}/` : `s3://bucket/${field}/`;
  const documentProcessingProfile = $derived(values.profileId === 'vertex-document-processing-ocr');
  const documentPrefixes = () => {
    const prefixes = values.document.at(['options', 'document_uri_prefixes']);
    return Array.isArray(prefixes) ? prefixes.filter((value) => typeof value === 'string').join('\n') : '';
  };
  function setDocumentPrefixes(value: string) {
    values.document.set(
      ['options', 'document_uri_prefixes'],
      value
        .split('\n')
        .map((prefix) => prefix.trim())
        .filter(Boolean)
    );
    onChange?.();
  }
</script>

{#if !advanced}
  <InputField
    label="Provider name"
    error={errors.name}
    bind:value={values.name}
    oninput={onChange}
    disabled={fieldsDisabled}
    required
  />
{:else}
  <FormField label="Authentication mode" error={errors.authMode}>
    {#snippet control(attributes)}
      {#if values.profileId || !disabled}
        <SelectField
          inline
          {...attributes}
          label="Authentication mode"
          bind:value={values.authMode}
          onchange={onChange}
          disabled={fieldsDisabled}
        >
          {#if !authOptions.some(([mode]) => mode === values.authMode)}<option value={values.authMode} disabled>
              Current authentication is incompatible
            </option>{/if}
          {#each authOptions as option (option[0])}
            <option value={option[0]}>{option[1]}</option>
          {/each}
        </SelectField>
      {:else}
        <input {...attributes} value={values.authMode} disabled />
      {/if}
    {/snippet}
  </FormField>
  <SelectField
    label="Serving credentials"
    full
    value={values.document.text(['credential_source']) || 'operator'}
    disabled={fieldsDisabled}
    onchange={(event) => {
      values.document.set(['credential_source'], event.currentTarget.value);
      onChange?.();
    }}
    options={credentialSourceOptions}
    hint="Caller mode requires X-OLP-Provider-Credential. Keep an operator credential for probes."
  />
{/if}
{#if showsEndpoint(values, spec) && advanced !== showEndpoint}
  <InputField
    label={spec.kind === 'azure_openai' ? 'Azure resource endpoint' : 'Endpoint'}
    error={errors.endpoint}
    full
    type="url"
    bind:value={values.endpoint}
    oninput={onChange}
    disabled={fieldsDisabled}
    required={spec.fields.some((field) => field.field === 'endpoint' && field.required)}
  />
{/if}
{#if hasApiVersion(spec) && advanced === (v1 || !spec.fields.some((field) => field.field === 'api_version' && field.required))}
  <InputField
    label="API version"
    error={errors.apiVersion}
    hint={v1 ? 'Azure v1 does not use a dated API version. Clear this field explicitly when migrating.' : undefined}
    bind:value={values.apiVersion}
    oninput={onChange}
    disabled={fieldsDisabled}
    required={!advanced}
  />
{/if}
{#if !advanced}
  {#if hasCloudRegion(spec)}
    <InputField
      label="Cloud region"
      error={errors.cloudRegion}
      bind:value={values.cloudRegion}
      oninput={onChange}
      disabled={fieldsDisabled}
      required
    />
  {/if}
  {#if hasCloudProject(spec)}
    <InputField
      label="Cloud project"
      error={errors.cloudProject}
      bind:value={values.cloudProject}
      oninput={onChange}
      disabled={fieldsDisabled}
      required
    />
  {/if}
  {#if batchStorageProfile}
    <InputField
      label="Batch input URI prefix"
      full
      value={batchStorageValue('input_uri_prefix')}
      oninput={(event) => setBatchStorageValue('input_uri_prefix', event.currentTarget.value)}
      disabled={fieldsDisabled}
      placeholder={batchStoragePlaceholder('input')}
      hint="Allowed batch input storage prefix."
    />
    <InputField
      label="Batch output URI prefix"
      full
      value={batchStorageValue('output_uri_prefix')}
      oninput={(event) => setBatchStorageValue('output_uri_prefix', event.currentTarget.value)}
      disabled={fieldsDisabled}
      placeholder={batchStoragePlaceholder('output')}
      hint="Must be operator-owned and end with /."
    />
    {#if values.profileId === 'bedrock-batch-inference'}
      <InputField
        label="Batch job IAM role ARN"
        full
        value={batchStorageValue('role_arn')}
        oninput={(event) => setBatchStorageValue('role_arn', event.currentTarget.value)}
        disabled={fieldsDisabled}
        placeholder="arn:aws:iam::123456789012:role/BedrockBatch"
      />
    {/if}
  {/if}
  {#if documentProcessingProfile}
    <TextareaField
      label="Document URI prefixes"
      full
      value={documentPrefixes()}
      oninput={(event) => setDocumentPrefixes(event.currentTarget.value)}
      disabled={fieldsDisabled}
      placeholder="gs://bucket/documents/"
      rows={3}
      hint="One GCS prefix per line; empty allows none."
    />
  {/if}
{/if}
{#if hasDeployment(spec) && advanced === v1}
  <InputField
    label="Cloud deployment"
    error={errors.deployment}
    bind:value={values.deployment}
    oninput={onChange}
    disabled={fieldsDisabled}
    required={!advanced}
  />
{/if}
