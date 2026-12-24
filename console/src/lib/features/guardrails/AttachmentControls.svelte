<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import CodeBlock from '#lib/components/CodeBlock.svelte';
  import ConfirmAction from '#lib/components/ConfirmAction.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { detachPolicy, getPolicyRevision, replaceAttachment, type Attachment, type Policy } from './api';

  let {
    value,
    policies,
    changed
  }: { value: Attachment & { id: string; etag: string }; policies: Policy[]; changed: () => Promise<void> } = $props();
  const access = useRole();
  const action = useAction();
  let revision = $state('');
  let inspected = $state<Awaited<ReturnType<typeof getPolicyRevision>> | null>(null);
  const revisionOptions = $derived(
    policies
      .filter((item) => item.active_revision_id && !item.retired_at)
      .map((item) => ({ value: item.active_revision_id, label: `${item.name} · ${item.active_revision_id}` }))
  );
</script>

<dl class="detail-list">
  <dt>Attached revision</dt>
  <dd><code>{value.policy_revision_id}</code></dd>
  <dt>Active policy revision</dt>
  <dd><code>{value.active_revision_id ?? 'None'}</code></dd>
</dl>
<div class="page-actions">
  {#if value.policy_id}
    <Button
      busy={action.busy}
      onclick={() =>
        action.run(
          () => getPolicyRevision(value.policy_id ?? '', value.policy_revision_id),
          (result) => {
            inspected = result;
          }
        )}
    >
      Inspect pinned revision
    </Button>
  {/if}
  {#if access.allows('DELETE /api/v1/guardrail-attachments/{attachment_id}')}
    <ConfirmAction
      danger
      label="Detach policy"
      description="Remove this policy attachment. Inherited policies from broader scopes still apply."
      identity={`${value.id}:${value.etag}`}
      run={(requestId) => detachPolicy(value, requestId)}
      done={changed}
    />
  {/if}
</div>
{#if inspected}<CodeBlock label="Pinned policy revision">{JSON.stringify(inspected, null, 2)}</CodeBlock>{/if}
{#if access.allows('PUT /api/v1/guardrail-attachments/{attachment_id}')}
  <div class="filter-bar">
    <SelectField
      label="Replacement active revision"
      placeholder="Choose policy"
      options={revisionOptions}
      bind:value={revision}
    />
    <ConfirmAction
      label="Replace attachment"
      description="Switch this attachment to the selected revision while retaining its scope and position."
      identity={`${value.id}:${value.etag}:${revision}`}
      disabled={!revision}
      run={(requestId) => replaceAttachment(value, revision, requestId)}
      done={changed}
    />
  </div>
{/if}
<FormErrorSummary message={action.error} />
