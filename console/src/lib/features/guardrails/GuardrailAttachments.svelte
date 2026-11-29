<script lang="ts">
  import AttachmentControls from './AttachmentControls.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import { scopeLabels } from './scopeLabels';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { errorMessage } from '#lib/management/http.js';
  import { GUARDRAIL_ATTACHMENT_SCOPES } from '#lib/management/enums.js';
  import type { useAction } from '#lib/editing/action.svelte.js';
  import type { useMutationIntent } from '#lib/editing/mutationIntent.svelte.js';
  import { attachPolicy as attachPolicyAPI, type Policy } from './api';
  import type { components } from '#lib/management/schema.js';

  type Attachment = components['schemas']['GuardrailAttachment'];

  let {
    action,
    refresh,
    attachIntent,
    items,
    policies,
    canEdit,
    busy,
    error = $bindable(),
    attachPolicy = $bindable(),
    scope = $bindable(),
    scopeID = $bindable(),
    order = $bindable(),
    onChanged
  }: {
    action: ReturnType<typeof useAction>;
    refresh: (current: () => boolean) => Promise<void>;
    attachIntent: ReturnType<typeof useMutationIntent>;
    items: Attachment[];
    policies: Policy[];
    canEdit: boolean;
    busy: boolean;
    error: string;
    attachPolicy: string;
    scope: Attachment['scope'];
    scopeID: string;
    order: number;
    onChanged: () => Promise<void>;
  } = $props();

  async function attach(event: SubmitEvent) {
    event.preventDefault();
    error = '';
    await action.run(
      () =>
        attachIntent.submit(
          {
            scope,
            scope_id: scope === 'installation' ? 'installation' : scopeID,
            policy_revision_id: attachPolicy,
            order
          },
          (input, requestId) => attachPolicyAPI(input, requestId)
        ),
      async (_, current) => {
        if (!current()) return;
        notify('Policy attached');
        await refresh(current);
      },
      { key: 'attach', failure: (cause) => errorMessage(cause) }
    );
    error = action.error;
  }
</script>

<section class="section" aria-labelledby="attachments-heading">
  <h2 id="attachments-heading">Attached policies</h2>
  <p class="section-help">
    Policies run for the installation, then the organization, project, route or
    toolset, and key. Each attachment adds safeguards, and a narrower scope
    cannot remove an inherited policy.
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
      <label class="form-field">
        Policy revision<select required bind:value={attachPolicy}>
          <option value="">
            Choose a policy
          </option>{#each policies as value (value.policy_id)}<option
              value={value.revision_id}
            >
              {value.name} · Revision {value.revision}
            </option>{/each}
        </select>
      </label>
      <label class="form-field">
        Scope<select bind:value={scope}>
          {#each GUARDRAIL_ATTACHMENT_SCOPES as value (value)}<option {value}>
              {scopeLabels[value]}
            </option>{/each}
        </select>
      </label>
      {#if scope !== 'installation'}<label class="form-field">
          Scope identifier<input required bind:value={scopeID} />
        </label>{/if}
      <label class="form-field">
        Position<input type="number" min="0" required bind:value={order} />
      </label>
      <div class="page-actions">
        <button
          class="button button-primary"
          disabled={busy ||
            !policies.some((policy) => policy.revision_id === attachPolicy)}
          aria-busy={action.key === 'attach' || undefined}
        >
          Attach policy
        </button>
      </div>
    </form>{/if}
</section>

<style>
  h3,
  p {
    overflow-wrap: anywhere;
  }
</style>
