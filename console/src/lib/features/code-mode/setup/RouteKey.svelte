<script lang="ts">
  import { onDestroy } from 'svelte';
  import { useQueryClient } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import SecretDialog from '#lib/components/SecretDialog.svelte';
  import { apiKeyKeys } from '#lib/domain/api-keys/api.js';
  import { useAction, useMutation } from '#lib/editing/action.svelte.js';
  import { formProblem } from '#lib/editing/validation.js';
  import { createApiKey } from '#lib/features/access/api-keys/api.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { codeKeys, listAllCodePools, saveCodePool, type CodePool, type CodeRoute } from '../api.js';

  async function assignRouteKey(pool: CodePool, keyId: string, refresh: boolean) {
    const current = refresh ? (await listAllCodePools(pool.project_id)).find(({ id }) => id === pool.id) : pool;
    if (!current || current.api_key_ids.includes(keyId)) return current;
    const { project_id, name, kind, owner_user_id, account_ids, account_weights, api_key_ids } = current;
    return saveCodePool({
      kind: 'update',
      current,
      body: {
        project_id,
        name,
        kind,
        owner_user_id,
        account_ids,
        account_weights,
        api_key_ids: [...api_key_ids, keyId]
      }
    });
  }

  let {
    route,
    pool,
    onAssigned,
    onBusyChange
  }: { route: CodeRoute; pool: CodePool; onAssigned: (pool: CodePool) => void; onBusyChange: (busy: boolean) => void } =
    $props();

  const access = useRole();
  const client = useQueryClient();
  const creation = useMutation();
  const assignment = useAction();
  const canAssign = $derived(
    access.allows('PUT /api/v1/code/pools/{id}') && (!pool.owner_user_id || pool.owner_user_id === access.user?.id)
  );
  const canCreate = $derived(canAssign && access.allows('POST /api/v1/api-keys'));
  let keyId = $state('');
  let secret = $state('');
  let assigned = $state.raw<CodePool>();
  const busy = $derived(creation.busy || assignment.busy);
  $effect(() => onBusyChange(busy));
  onDestroy(() => onBusyChange(false));

  function create() {
    if (!canCreate || busy || keyId) return;
    void creation.submit(
      { name: route.slug, project_id: route.project_id, scopes: ['inference'], allowed_routes: [route.slug] },
      createApiKey,
      (key) => {
        keyId = key.id;
        secret = key.secret;
        void client.invalidateQueries({ queryKey: apiKeyKeys.root });
        assign();
      }
    );
  }

  function assign() {
    if (!canAssign || assignment.busy || !keyId || assigned) return;
    const refresh = assignment.conflict;
    void assignment.run(
      () => assignRouteKey(pool, keyId, refresh),
      (saved) => {
        if (!saved) {
          assignment.check(formProblem('The pool is no longer available.'));
          return;
        }
        assigned = saved;
        void client.invalidateQueries({ queryKey: codeKeys.root });
        if (!secret) onAssigned(saved);
      }
    );
  }

  function dismissSecret() {
    secret = '';
    if (assigned) onAssigned(assigned);
  }
</script>

{#snippet status()}
  {#if assigned}
    <p role="status">Key assigned to {assigned.name}.</p>
  {:else if assignment.error}
    <Callout tone="danger" title="Key created, but assignment failed.">
      {assignment.error}
      {#snippet actions()}
        <Button onclick={assign} disabled={!canAssign}>Retry assignment</Button>
      {/snippet}
    </Callout>
  {:else}
    <p role="status">Assigning key to {pool.name}…</p>
  {/if}
{/snippet}

{#if secret}
  <SecretDialog
    title="Copy this key now"
    description="You won’t be able to see it again after closing this dialog."
    onClose={dismissSecret}
  >
    {#snippet children(close)}
      <code class="code-block">{secret}</code>
      {@render status()}
      <div class="form-actions">
        <CopyButton value={secret} label="Copy key" autofocus />
        <Button variant="primary" onclick={close}>I have saved the key</Button>
      </div>
    {/snippet}
  </SecretDialog>
{:else if keyId}
  {@render status()}
{:else if !canCreate}
  <p class="section-help">You need permission to create API keys and update this pool.</p>
{:else}
  {#if creation.error}<Callout tone="danger">{creation.error}</Callout>{/if}
  <Button {busy} onclick={create}>Create key for this route</Button>
{/if}
