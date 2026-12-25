<script lang="ts">
  import CheckField from '#lib/components/CheckField.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { FIELDS } from '#lib/copy/glossary.js';
  import { agentPublicationOptions, limitTemplateOptions, toolsetOptions } from '#lib/domain/options.js';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import NamedLimitFields from '#lib/features/budgets/NamedLimitFields.svelte';
  import AttributionFields from '../attribution/AttributionFields.svelte';
  import PolicyFields from '../end-users/PolicyFields.svelte';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import type { PolicyField, ApiKeyFormState, EndUserSource } from './apiKeyPolicy.js';
  import type { components } from '#lib/management/schema.js';

  let {
    form = $bindable(),
    errors,
    canManage,
    projectId = '',
    toggle,
    touch
  }: {
    form: ApiKeyFormState;
    errors: FieldErrors<PolicyField>;
    canManage: boolean;
    projectId?: string;
    toggle: (list: string[], value: string, checked: boolean) => string[];
    touch: () => void;
  } = $props();

  const trimmedProjectId = $derived(projectId.trim());

  const scopeLabels: Record<components['schemas']['WorkloadMapping']['scopes'][number], string> = {
    inference: 'Inference requests',
    models_read: 'Model listing',
    guardrails: 'Guardrail evaluation',
    tools: 'Toolset access',
    agents: 'Agent access',
    traces_write: 'Trace ingestion',
    delegate: 'Delegation consent'
  };
  const endUserSourceLabels: Record<EndUserSource, string> = {
    header: 'X-OLP-End-User header',
    native: 'Native JSON field'
  };
</script>

<fieldset class="checks">
  <legend>Scopes </legend>{#each Object.entries(scopeLabels) as scope (scope[0])}<CheckField
      checked={form.scopes.includes(scope[0])}
      disabled={!canManage}
      onchange={(event) => (form.scopes = toggle(form.scopes, scope[0], event.currentTarget.checked))}
      label={scope[1]}
    />{/each}
</fieldset>
<div class="form-grid">
  <FormField label="Allowed published toolsets" error={errors.allowedToolsets} hint="Blank denies all.">
    {#snippet control(attributes)}
      <EntityPicker
        {...attributes}
        multiple
        source={toolsetOptions}
        emptyLabel="Choose published toolsets"
        disabled={!canManage}
        bind:value={form.allowedToolsets}
        onchange={() => touch()}
      />
    {/snippet}
  </FormField>
  <FormField label="Allowed published agents" error={errors.allowedAgents} hint="Blank denies all.">
    {#snippet control(attributes)}
      <EntityPicker
        {...attributes}
        multiple
        source={agentPublicationOptions}
        emptyLabel="Choose published agents"
        disabled={!canManage}
        bind:value={form.allowedAgents}
        onchange={() => touch()}
      />
    {/snippet}
  </FormField>
</div>
<fieldset class="checks">
  <legend>Provider state</legend>
  <CheckField bind:checked={form.allowProviderState} disabled={!canManage} label="Allow provider-retained state" />
  <p class="section-help">May retain user content at the upstream provider.</p>
</fieldset>
<fieldset class="checks">
  <legend>Response metadata</legend>
  <CheckField
    bind:checked={form.forbidResponseCache}
    disabled={!canManage}
    label="Forbid response caching for this key"
  />
  <CheckField bind:checked={form.responseMetadata} disabled={!canManage} label="Add gateway metadata headers" />
  <p class="section-help">Adds X-OLP-* routing headers to responses.</p>
</fieldset>
<fieldset class="checks">
  <legend>End-user identity</legend>
  <SelectField
    label={FIELDS.endUserIdentifierSource.label}
    full
    bind:value={form.endUserSource}
    disabled={!canManage}
    placeholder="Not required"
    options={Object.entries(endUserSourceLabels).map(([value, label]) => ({ value, label }))}
    hint={FIELDS.endUserIdentifierSource.hint}
  />
</fieldset>
<PolicyFields bind:form={form.endUserPolicy} prefix="key-end-user" disabled={!canManage} projectId={trimmedProjectId} />
<TextareaField
  label="Allowed client networks"
  full
  rows={3}
  bind:value={form.allowedCIDRs}
  disabled={!canManage}
  error={errors.allowedCIDRs}
  hint="One IPv4/IPv6 CIDR per line. Blank allows all."
  placeholder="192.0.2.0/24&#10;2001:db8::/32"
/>
<InputField
  label="Rotation reminder interval (days)"
  full
  inputmode="numeric"
  bind:value={form.rotationIntervalDays}
  error={errors.rotationIntervalDays}
  placeholder="No scheduled reminder"
  disabled={!canManage}
  hint="1–3650 days."
/>
{#if trimmedProjectId}
  <FormField
    label="Limit template"
    full
    error={errors.limitTemplate}
    hint="Stricter of template or inline limit applies."
  >
    {#snippet control(attributes)}
      {#key trimmedProjectId}
        <EntityPicker
          {...attributes}
          source={limitTemplateOptions(trimmedProjectId)}
          emptyLabel="Choose a limit template"
          allowCustom
          disabled={!canManage}
          manualLabel="Enter template name"
          manualPlaceholder="Template name"
          bind:value={form.limitTemplate}
          onchange={() => touch()}
        />
      {/key}
    {/snippet}
  </FormField>
{:else}
  <InputField
    label="Limit template"
    full
    bind:value={form.limitTemplate}
    error={errors.limitTemplate}
    maxlength={100}
    disabled={!canManage}
    hint="Stricter of template or inline limit applies."
  />
{/if}
<NamedLimitFields kind="route" bind:form={form.routeLimits} disabled={!canManage} />
<NamedLimitFields kind="model" bind:form={form.modelLimits} disabled={!canManage} />
<AttributionFields bind:form={form.attributionPolicy} disabled={!canManage} />
<fieldset class="checks">
  <legend>{FIELDS.allowedAttributionKeys.label}</legend>
  <p>{FIELDS.allowedAttributionKeys.hint}</p>
  <label for="allowed-attribution-keys"> Attribution keys (comma separated) </label>
  <input
    id="allowed-attribution-keys"
    value={form.allowedAttributionKeys.join(', ')}
    disabled={!canManage}
    placeholder="team, env"
    onchange={(event) => {
      form.allowedAttributionKeys = [
        ...new Set(
          event.currentTarget.value
            .split(',')
            .map((key) => key.trim())
            .filter(Boolean)
        )
      ];
      touch();
    }}
  />
</fieldset>

<style>
  .checks {
    display: flex;
    flex-wrap: wrap;
    gap: 0.25rem 1.25rem;
  }

  .checks legend {
    width: 100%;
    margin-bottom: 0.5rem;
    font-weight: 500;
  }

  .checks :global(label) {
    min-height: var(--control-height);
  }
</style>
