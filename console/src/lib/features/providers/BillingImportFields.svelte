<script lang="ts">
  import FormField from '#lib/components/FormField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import type {
    BillingField,
    BillingImportFormValues
  } from './billingImportForm.js';

  let {
    form = $bindable(),
    errors,
    kind,
    azure,
    editing,
    savedEnabled,
    scopeLabel,
    busy,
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
    onSubmit: (event: SubmitEvent) => void;
    onRunNow: () => void;
    onRemove: () => void;
  } = $props();
  const awsAuthModeLabels: Record<
    BillingImportFormValues['awsAuthMode'],
    string
  > = { static: 'Access keys', workload: 'Workload identity' };
  const azureAuthModeLabels: Record<
    Exclude<BillingImportFormValues['authMode'], ''>,
    string
  > = {
    azure_default: 'Workload identity',
    azure_client_secret: 'Client secret'
  };
  const googleAuthModeLabels: Record<
    Exclude<BillingImportFormValues['googleAuthMode'], 'keep'>,
    string
  > = { service_account: 'Service account key', adc: 'Workload identity' };
</script>

<form onsubmit={onSubmit}>
  <fieldset disabled={busy}>
    <div class="form-grid">
      {#if kind === 'bedrock'}
        <InputField
          label="Payer account ID"
          error={errors.payerAccount}
          bind:value={form.payerAccount}
        />
        <InputField
          label="S3 bucket"
          error={errors.bucket}
          bind:value={form.bucket}
        />
        <InputField
          label="CUR report prefix"
          error={errors.reportPrefix}
          placeholder="prefix/report-name"
          bind:value={form.reportPrefix}
        />
        <InputField
          label="S3 region"
          error={errors.region}
          placeholder="us-east-1"
          bind:value={form.region}
        />
        <FormField label="Linked account IDs" error={errors.linkedAccounts}>
          {#snippet control(attributes)}
            <textarea {...attributes} rows={3} bind:value={form.linkedAccounts}
            ></textarea><small>
              One 12-digit ID per line, leave empty for all linked accounts
            </small>
          {/snippet}
        </FormField>
        {#if editing}<div class="form-field">
            <label class="check-field">
              <input
                type="checkbox"
                bind:checked={form.replaceCredential}
              />Replace billing credential
            </label>
          </div>{/if}
        {#if !editing || form.replaceCredential}
          <div class="form-field">
            <label for="aws-auth">Authentication</label><select
              id="aws-auth"
              bind:value={form.awsAuthMode}
            >
              {#each Object.entries(awsAuthModeLabels) as [value, label] (value)}
                <option {value}>{label}</option>
              {/each}
            </select>
          </div>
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
            <div class="form-field">
              <label for="aws-token">Session token (optional)</label><input
                id="aws-token"
                type="password"
                autocomplete="off"
                bind:value={form.sessionToken}
              />
            </div>
          {/if}
        {/if}
        <p class="section-help">
          Use a legacy CSV CUR export with create-new-versions enabled and grant
          list and read access to this report
        </p>
      {:else if azure}
        <InputField
          label="Billing scope resource ID"
          error={errors.billingScope}
          bind:value={form.billingScope}
        />
        <InputField
          label="Export name"
          error={errors.exportName}
          bind:value={form.exportName}
        />
        <InputField
          label="Storage account"
          error={errors.storageAccount}
          bind:value={form.storageAccount}
        />
        <InputField
          label="Container"
          error={errors.container}
          bind:value={form.container}
        />
        <div class="form-field">
          <label for="billing-azure-prefix">
            Storage directory prefix
          </label><input id="billing-azure-prefix" bind:value={form.prefix} />
        </div>
        <FormField label="Subscription IDs" error={errors.scopeText}>
          {#snippet control(attributes)}
            <textarea {...attributes} rows={3} bind:value={form.scopeText}
            ></textarea><small>
              One ID per line. Empty includes all subscriptions in the export.
            </small>
          {/snippet}
        </FormField>
        <SelectField
          label="Azure credential"
          error={errors.authMode}
          bind:value={form.authMode}
        >
          <option value="">
            {editing ? 'Keep stored credential' : 'Choose a credential'}
          </option>
          {#each Object.entries(azureAuthModeLabels) as [value, label] (value)}
            <option {value}>{label}</option>
          {/each}
        </SelectField>
        {#if form.authMode === 'azure_client_secret'}
          <InputField
            label="Tenant ID"
            error={errors.tenantId}
            bind:value={form.tenantId}
          />
          <InputField
            label="Client ID"
            error={errors.clientId}
            bind:value={form.clientId}
          />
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
          <div class="form-field">
            <label for="billing-auth-mode">Billing authentication</label>
            <select
              id="billing-auth-mode"
              bind:value={form.googleAuthMode}
              onchange={() => {
                form.adminKey = '';
              }}
            >
              {#if editing}<option value="keep">
                  Keep existing credential
                </option>{/if}
              {#each Object.entries(googleAuthModeLabels) as [value, label] (value)}
                <option {value}>{label}</option>
              {/each}
            </select>
          </div>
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
          <InputField
            label="Billing account ID"
            error={errors.billingAccountID}
            bind:value={form.billingAccountID}
          />
          <InputField
            label="BigQuery project ID"
            error={errors.bigQueryProjectID}
            bind:value={form.bigQueryProjectID}
          />
          <InputField
            label="Dataset ID"
            error={errors.datasetID}
            bind:value={form.datasetID}
          />
          <InputField
            label="Detailed export table ID"
            error={errors.tableID}
            bind:value={form.tableID}
          />
        {/if}
        <FormField label={scopeLabel} error={errors.scopeText}>
          {#snippet control(attributes)}
            <textarea
              {...attributes}
              rows={3}
              bind:value={form.scopeText}
              placeholder={kind === 'vertex_ai'
                ? 'workload-project'
                : kind === 'openai'
                  ? 'proj_…'
                  : 'wrkspc_… or default'}></textarea>
            <small>
              One ID per line. Leave empty to include all projects or
              workspaces.
            </small>
          {/snippet}
        </FormField>
      {/if}
      <div class="form-field">
        <label class="check-field">
          <input type="checkbox" bind:checked={form.enabled} />Enabled
        </label>
      </div>
    </div>
    <div class="form-actions">
      <button
        class="button button-secondary"
        type="submit"
        aria-busy={busy}
        disabled={busy}
      >
        {busy ? 'Saving…' : editing ? 'Save import' : 'Create import'}
      </button>
      {#if editing}
        <button
          class="button button-secondary"
          type="button"
          disabled={busy || !savedEnabled}
          onclick={onRunNow}
        >
          Run now
        </button>
        <button
          class="button button-quiet"
          type="button"
          disabled={busy}
          onclick={onRemove}
        >
          Remove
        </button>
      {/if}
    </div>
    {#if editing && !savedEnabled}
      <p class="section-help">
        Enable and save the billing import to run it manually.
      </p>
    {/if}
  </fieldset>
</form>

<style>
  fieldset {
    display: grid;
    min-width: 0;
    gap: var(--space);
    padding: 0;
  }
</style>
