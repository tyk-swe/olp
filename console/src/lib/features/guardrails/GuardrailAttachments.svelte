<script lang="ts">
  import { resolve } from '$app/paths';
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import FormRequiredLegend from '#lib/components/FormRequiredLegend.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import type { EntitySource } from '#lib/components/entityOptions.js';
  import {
    apiKeyOptions,
    organizationOptions,
    projectOptions,
    routeIdOptions,
    toolsetOptions
  } from '#lib/domain/options.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { errorMessage } from '#lib/management/http.js';
  import { GUARDRAIL_ATTACHMENT_SCOPES } from '#lib/management/enums.js';
  import type { components } from '#lib/management/schema.js';
  import AttachmentControls from './AttachmentControls.svelte';
  import { attachPolicy as attachPolicyAPI, type Policy } from './api';
  import { scopeLabels } from './scopeLabels';

  type Attachment = components['schemas']['GuardrailAttachment'];

  let {
    refresh,
    items,
    policies,
    canEdit,
    onChanged,
    onPreview
  }: {
    refresh: (current: () => boolean) => Promise<void>;
    items: Attachment[];
    policies: Policy[];
    canEdit: boolean;
    onChanged: () => Promise<void>;
    onPreview?: (attachment: Attachment) => void;
  } = $props();

  const attachMutation = useMutation();
  const draft = $state({ policy: '', scope: 'project' as Attachment['scope'], scopeID: '', order: 0 });
  const policyOptions = $derived(
    policies.map((value) => ({ value: value.revision_id, label: `${value.name} · Revision ${value.revision}` }))
  );
  const scopeOptions = GUARDRAIL_ATTACHMENT_SCOPES.map((value) => ({ value, label: scopeLabels[value] }));

  const orgsQuery = organizationOptions();
  const projectsQuery = projectOptions();
  const routesQuery = routeIdOptions();
  const toolsetsQuery = toolsetOptions();
  const keysQuery = apiKeyOptions();

  const scopeSources: Record<
    Exclude<Attachment['scope'], 'installation'>,
    { source: EntitySource; label: string; emptyLabel: string }
  > = {
    organization: { source: organizationOptions, label: 'Organization', emptyLabel: 'Choose an organization' },
    project: { source: projectOptions, label: 'Project', emptyLabel: 'Choose a project' },
    route: { source: routeIdOptions, label: 'Route', emptyLabel: 'Choose a route' },
    toolset: { source: toolsetOptions, label: 'Toolset', emptyLabel: 'Choose a toolset' },
    'api-key': { source: apiKeyOptions, label: 'API key', emptyLabel: 'Choose an API key' }
  };

  const activeScopePicker = $derived(draft.scope === 'installation' ? null : scopeSources[draft.scope]);

  function resolveScopeTarget(
    scope: Attachment['scope'],
    scopeId: string
  ): { name: string | null; href: string | null } {
    if (scope === 'installation') return { name: 'Installation', href: null };
    if (scope === 'organization') {
      const found = orgsQuery.data?.find((item) => item.value === scopeId);
      return { name: found?.label ?? null, href: found ? resolve('organizations') : null };
    }
    if (scope === 'project') {
      const found = projectsQuery.data?.find((item) => item.value === scopeId);
      return { name: found?.label ?? null, href: found ? resolve(`projects/${scopeId}`) : null };
    }
    if (scope === 'route') {
      const found = routesQuery.data?.find((item) => item.value === scopeId);
      return { name: found?.label ?? null, href: found ? resolve(`routes/${scopeId}`) : null };
    }
    if (scope === 'toolset') {
      const found = toolsetsQuery.data?.find((item) => item.value === scopeId);
      return { name: found?.label ?? null, href: found ? resolve('agents/toolsets') : null };
    }
    if (scope === 'api-key') {
      const found = keysQuery.data?.find((item) => item.value === scopeId);
      return { name: found?.label ?? null, href: found ? resolve(`keys/${scopeId}`) : null };
    }
    return { name: null, href: null };
  }

  function resolvePolicyRevision(revisionId: string) {
    return policies.find((policy) => policy.revision_id === revisionId);
  }

  async function attach(event: SubmitEvent) {
    event.preventDefault();
    await attachMutation.submit(
      {
        scope: draft.scope,
        scope_id: draft.scope === 'installation' ? 'installation' : draft.scopeID,
        policy_revision_id: draft.policy,
        order: draft.order
      },
      (input, requestId) => attachPolicyAPI(input, requestId),
      async (_, current) => {
        if (!current()) return;
        notify('Policy attached');
        await refresh(current);
      },
      { key: 'attach', failure: (cause) => errorMessage(cause) }
    );
  }
</script>

<FormErrorSummary message={attachMutation.error} />

<section class="section" aria-labelledby="attachments-heading">
  <h2 id="attachments-heading">Attached policies</h2>
  {#if !items.length}<EmptyState title="No policies attached">
      Attach a guardrail policy below to enforce checks on installation, project, or route traffic.
    </EmptyState>{:else}<ul>
      {#each items as value (value.id)}
        {@const target = resolveScopeTarget(value.scope, value.scope_id)}
        {@const policy = resolvePolicyRevision(value.policy_revision_id)}
        <li class="card stack-card">
          <div class="attachment-header">
            <div class="attachment-title">
              <h3>
                {scopeLabels[value.scope]} ·
                {#if target.name && target.href}
                  <a class="table-link" href={target.href}>{target.name}</a>
                {:else if target.name}
                  {target.name}
                {:else}
                  Restricted {scopeLabels[value.scope].toLowerCase()}
                {/if}
              </h3>
              <p class="muted">
                Position {value.order} ·
                {#if policy}
                  <a class="table-link" href={resolve('guardrails/policies')}>
                    {policy.name} · Revision {policy.revision}
                  </a>
                {:else}
                  Restricted policy
                {/if}
              </p>
            </div>
            {#if onPreview}
              <Button small srContext={target.name ?? scopeLabels[value.scope]} onclick={() => onPreview(value)}>
                Preview
              </Button>
            {/if}
          </div>
          <Advanced label="IDs" defer={false}>
            <dl class="detail-list id-details">
              {#if value.scope !== 'installation'}
                <dt>Scope ID</dt>
                <dd class="id-meta">
                  <code>{value.scope_id}</code>
                  <CopyButton value={value.scope_id} label="Copy ID" context={`scope ${value.scope_id}`} />
                </dd>
              {/if}
              <dt>Policy revision ID</dt>
              <dd class="id-meta">
                <code>{value.policy_revision_id}</code>
                <CopyButton
                  value={value.policy_revision_id}
                  label="Copy ID"
                  context={`policy revision ${value.policy_revision_id}`}
                />
              </dd>
            </dl>
          </Advanced>
          {#if value.id && value.etag}{#key value.policy_revision_id}<AttachmentControls
                value={{ ...value, id: value.id, etag: value.etag }}
                {policies}
                changed={onChanged}
              />{/key}{/if}
        </li>
      {/each}
    </ul>{/if}
  {#if canEdit}<form class="card form-card" onsubmit={attach}>
      <h2>Attach a policy</h2>
      <FormRequiredLegend />
      <SelectField
        label="Policy revision"
        required
        placeholder="Choose a policy"
        options={policyOptions}
        bind:value={draft.policy}
      />
      <SelectField
        label="Scope"
        options={scopeOptions}
        bind:value={draft.scope}
        onchange={() => {
          draft.scopeID = '';
        }}
      />
      {#if activeScopePicker}
        <FormField label={activeScopePicker.label} required>
          {#snippet control(attributes)}
            {#key draft.scope}
              <EntityPicker
                {...attributes}
                source={activeScopePicker.source}
                emptyLabel={activeScopePicker.emptyLabel}
                bind:value={draft.scopeID}
              />
            {/key}
          {/snippet}
        </FormField>
      {/if}
      <InputField label="Position" type="number" min={0} required bind:value={draft.order} />
      <div class="page-actions">
        <Button
          variant="primary"
          type="submit"
          busy={attachMutation.busy}
          disabled={!policies.some((policy) => policy.revision_id === draft.policy)}
        >
          Attach policy
        </Button>
      </div>
    </form>{/if}
</section>

<style>
  h3,
  p {
    overflow-wrap: anywhere;
  }

  .attachment-header {
    display: flex;
    flex-wrap: wrap;
    align-items: flex-start;
    justify-content: space-between;
    gap: 0.75rem 1rem;
  }

  .attachment-title {
    min-width: 0;
  }

  .id-details {
    margin: 0;
  }

  .id-meta {
    display: inline-flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.375rem;
    font-size: var(--text-caption);
    font-weight: 400;
  }
</style>
