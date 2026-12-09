<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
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
    onChanged
  }: {
    refresh: (current: () => boolean) => Promise<void>;
    items: Attachment[];
    policies: Policy[];
    canEdit: boolean;
    onChanged: () => Promise<void>;
  } = $props();

  const attachMutation = useMutation();
  const draft = $state({ policy: '', scope: 'project' as Attachment['scope'], scopeID: '', order: 0 });
  const policyOptions = $derived(
    policies.map((value) => ({ value: value.revision_id, label: `${value.name} · Revision ${value.revision}` }))
  );
  const scopeOptions = GUARDRAIL_ATTACHMENT_SCOPES.map((value) => ({ value, label: scopeLabels[value] }));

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
  <p class="section-help">
    Policies run for the installation, then the organization, project, route or toolset, and key. Each attachment adds
    safeguards, and a narrower scope cannot remove an inherited policy.
  </p>
  {#if !items.length}<EmptyState title="No policies attached">
      Attach a policy to apply its checks to traffic.
    </EmptyState>{:else}<ul>
      {#each items as value (value.id)}<li class="card stack-card">
          <h3>{scopeLabels[value.scope]} · <code>{value.scope_id}</code></h3>
          <p class="muted">
            Position {value.order} · Policy revision
            <code>{value.policy_revision_id}</code>
          </p>
          {#if value.id && value.etag}{#key value.policy_revision_id}<AttachmentControls
                value={{ ...value, id: value.id, etag: value.etag }}
                {policies}
                changed={onChanged}
              />{/key}{/if}
        </li>{/each}
    </ul>{/if}
  {#if canEdit}<form class="card form-card" onsubmit={attach}>
      <h2>Attach a policy</h2>
      <SelectField
        label="Policy revision"
        required
        placeholder="Choose a policy"
        options={policyOptions}
        bind:value={draft.policy}
      />
      <SelectField label="Scope" options={scopeOptions} bind:value={draft.scope} />
      {#if draft.scope !== 'installation'}<InputField
          label="Scope identifier"
          required
          bind:value={draft.scopeID}
        />{/if}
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
</style>
