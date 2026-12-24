<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import type { BillingField, BillingImportFormValues } from './billingImportForm.js';

  let {
    form = $bindable(),
    errors,
    kind,
    azure,
    editing,
    savedEnabled,
    scopeLabel,
    busy,
    busyAction = '',
    onSubmit,
    onRunNow,
    onRemove
  }: {
    form: BillingImportFormValues;
    errors: FieldErrors<BillingField>;
    kind: string;
    azure: boolean;
    editing: boolean;
    savedEnabled: boolean;
    scopeLabel: string;
    busy: boolean;
    busyAction?: 'save' | 'run' | 'remove' | '';
    onSubmit: (event: SubmitEvent) => void;
    onRunNow: () => void;
    onRemove: () => void;
  } = $props();
  const awsAuthModeLabels: Record<BillingImportFormValues['awsAuthMode'], string> = {
    static: 'Access keys',
    workload: 'Workload identity'
  };
  const azureAuthModeOptions = [
    { value: 'azure_default', label: 'Workload identity' },
    { value: 'azure_client_secret', label: 'Client secret' }
  ] as const;
  const googleAuthModeOptions = $derived([
    ...(editing ? [{ value: 'keep', label: 'Keep existing credential' } as const] : []),
    { value: 'service_account', label: 'Service account key' } as const,
    { value: 'adc', label: 'Workload identity' } as const
  ]);
</script>

<form onsubmit={onSubmit}>
  <fieldset class="stack" disabled={busy}>
    <div class="form-grid">
      {#if kind === 'bedrock'}
        <InputField label="Payer account ID" error={errors.payerAccount} bind:value={form.payerAccount} />
        <InputField label="S3 bucket" error={errors.bucket} bind:value={form.bucket} />
        <InputField
          label="CUR report prefix"
          error={errors.reportPrefix}
          placeholder="prefix/report-name"
          bind:value={form.reportPrefix}
        />
        <InputField label="S3 region" error={errors.region} placeholder="us-east-1" bind:value={form.region} />
        <TextareaField
          label="Linked account IDs"
          error={errors.linkedAccounts}
          hint="One 12-digit ID per line; blank = all."
          rows={3}
          bind:value={form.linkedAccounts}
        />
        {#if editing}<CheckField label="Replace billing credential" bind:checked={form.replaceCredential} />{/if}
        {#if !editing || form.replaceCredential}
          <SelectField label="Authentication" bind:value={form.awsAuthMode} options={awsAuthModeLabels} />
          {#if form.awsAuthMode === 'static'}
            <InputField
              label="Access key ID"
              error={errors.accessKeyId}
              type="password"
              autocomplete="off"
              bind:value={form.accessKeyId}
            />
            <InputField
              label="Secret access key"
              error={errors.secretAccessKey}
              type="password"
              autocomplete="off"
              bind:value={form.secretAccessKey}
            />
            <InputField
              label="Session token (optional)"
              type="password"
              autocomplete="off"
              bind:value={form.sessionToken}
            />
          {/if}
        {/if}
        <p class="section-help">
          Use a legacy CSV CUR export with create-new-versions enabled and grant list and read access to this report
        </p>
      {:else if azure}
        <InputField label="Billing scope resource ID" error={errors.billingScope} bind:value={form.billingScope} />
        <InputField label="Export name" error={errors.exportName} bind:value={form.exportName} />
        <InputField label="Storage account" error={errors.storageAccount} bind:value={form.storageAccount} />
        <InputField label="Container" error={errors.container} bind:value={form.container} />
        <InputField label="Storage directory prefix" bind:value={form.prefix} />
        <TextareaField
          label="Subscription IDs"
          error={errors.scopeText}
          hint="One ID per line; blank = all."
          rows={3}
          bind:value={form.scopeText}
        />
        <SelectField
          label="Azure credential"
          error={errors.authMode}
          bind:value={form.authMode}
          placeholder={editing ? 'Keep stored credential' : 'Choose a credential'}
          options={azureAuthModeOptions}
        />
        {#if form.authMode === 'azure_client_secret'}
          <InputField label="Tenant ID" error={errors.tenantId} bind:value={form.tenantId} />
          <InputField label="Client ID" error={errors.clientId} bind:value={form.clientId} />
          <InputField
            label="Client secret"
            error={errors.clientSecret}
            type="password"
            autocomplete="off"
            bind:value={form.clientSecret}
          />
        {/if}
      {:else}
        {#if kind === 'vertex_ai'}
          <SelectField
            label="Billing authentication"
            bind:value={form.googleAuthMode}
            options={googleAuthModeOptions}
            onchange={() => {
              form.adminKey = '';
            }}
          />
        {/if}
        {#if kind !== 'vertex_ai' || form.googleAuthMode === 'service_account'}
          <InputField
            label={kind === 'vertex_ai' ? 'Service account JSON' : 'Admin key'}
            error={errors.adminKey}
            type="password"
            autocomplete="off"
            bind:value={form.adminKey}
            placeholder={kind === 'vertex_ai'
              ? 'Paste the service account JSON'
              : editing
                ? 'Blank keeps the stored key'
                : 'sk-admin-…'}
          />
        {/if}
        {#if kind === 'vertex_ai'}
          <InputField label="Billing account ID" error={errors.billingAccountID} bind:value={form.billingAccountID} />
          <InputField
            label="BigQuery project ID"
            error={errors.bigQueryProjectID}
            bind:value={form.bigQueryProjectID}
          />
          <InputField label="Dataset ID" error={errors.datasetID} bind:value={form.datasetID} />
          <InputField label="Detailed export table ID" error={errors.tableID} bind:value={form.tableID} />
        {/if}
        <TextareaField
          label={scopeLabel}
          error={errors.scopeText}
          hint="One ID per line; blank = all."
          rows={3}
          bind:value={form.scopeText}
          placeholder={kind === 'vertex_ai' ? 'workload-project' : kind === 'openai' ? 'proj_…' : 'wrkspc_… or default'}
        />
      {/if}
      <CheckField label="Enabled" bind:checked={form.enabled} />
    </div>
    <div class="form-actions">
      <Button type="submit" busy={busyAction ? busyAction === 'save' : busy} disabled={busy}>
        {(busyAction ? busyAction === 'save' : busy) ? 'Saving…' : editing ? 'Save import' : 'Create import'}
      </Button>
      {#if editing}
        <Button busy={busyAction === 'run'} disabled={busy || !savedEnabled} onclick={onRunNow}>Run now</Button>
        <Button variant="quiet" busy={busyAction === 'remove'} disabled={busy} onclick={onRemove}>Remove</Button>
      {/if}
    </div>
    {#if editing && !savedEnabled}
      <p class="section-help">Enable and save the billing import to run it manually.</p>
    {/if}
  </fieldset>
</form>
