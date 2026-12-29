<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import { onMount } from 'svelte';
  import { goto } from '$app/navigation';
  import { resolve } from '$app/paths';
  import Callout from '#lib/components/Callout.svelte';
  import ConfirmAction from '#lib/components/ConfirmAction.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import TruncatedValue from '#lib/components/TruncatedValue.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { createQuery } from '@tanstack/svelte-query';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { errorMessage, needsReauthentication } from '#lib/management/http.js';
  import { formatBytes, shortDigest } from '#lib/format.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { listOidcIdentities } from '#lib/domain/profile/api.js';
  import { beginIdentityReauthentication } from '#lib/features/identity/profile/api.js';
  import ReauthenticateDialog from '#lib/features/identity/profile/ReauthenticateDialog.svelte';
  import { reauthenticateWithPassword } from '#lib/features/identity/profile/reauthentication.js';
  import { agentKeys } from '#lib/features/agents/queries.js';
  import {
    listMCPExecutables,
    reviewMCPExecutable,
    permitMCPExecutable,
    revokeMCPExecutable,
    type MCPExecutablePermission
  } from './executablesApi.js';

  const access = useRole();
  const canManage = $derived(access.allows('GET /api/v1/mcp-executables'));
  const files = createQuery(() => ({
    queryKey: agentKeys.mcpExecutables(),
    queryFn: ({ signal }) => listMCPExecutables(signal),
    enabled: canManage
  }));

  let review = $state<MCPExecutablePermission | null>(null);
  let acknowledged = $state(false);
  let reauthenticating = $state(false);
  let singleSignOn = $state(false);

  onMount(() => {
    const search = new URLSearchParams(window.location.search);
    if (search.get('reauthenticated') === 'mcp_executable_permit') {
      goto(resolve('mcp-servers'), { shallow: true, replace: true });
      notify('Identity verified. Review the executable and permit it within five minutes.');
    }
  });

  const mcpAction = useAction();
  const refreshAction = useAction();
  const busy = $derived(mcpAction.busy || refreshAction.busy);

  async function inspect(name: string) {
    acknowledged = false;
    refreshAction.dismiss();
    await mcpAction.run(
      () => reviewMCPExecutable(name),
      (loaded) => {
        review = loaded;
      },
      { key: 'inspect' }
    );
  }

  async function identity() {
    await mcpAction.run(
      async () => {
        const identities = await listOidcIdentities();
        if (identities.has_local_password) return { kind: 'password' as const, identities };
        return { kind: 'sso' as const, redirect: await beginIdentityReauthentication('mcp_executable_permit') };
      },
      (result) => {
        if (result.kind === 'password') {
          singleSignOn = result.identities.oidc_reauthentication_available === true;
          reauthenticating = true;
          return;
        }
        window.location.assign(result.redirect);
      },
      { key: 'identity' }
    );
  }

  async function permit() {
    const selected = review;
    if (!selected || !acknowledged) return;
    let failureCause: unknown;
    const committed = await mcpAction.run(
      () => permitMCPExecutable(selected),
      (updated) => {
        review = updated;
        acknowledged = false;
      },
      {
        key: 'permit',
        failure: (cause) => {
          failureCause = cause;
          return errorMessage(cause);
        }
      }
    );
    if (!committed && needsReauthentication(failureCause)) {
      await identity();
    }
  }

  async function confirm(password: string) {
    const ok = await mcpAction.run(() => reauthenticateWithPassword(password, 'mcp_executable_permit'), undefined, {
      key: 'confirm'
    });
    if (!ok) return;
    reauthenticating = false;
    await permit();
  }

  async function singleSignOnIdentity() {
    await mcpAction.run(
      async () => {
        window.location.assign(await beginIdentityReauthentication('mcp_executable_permit'));
      },
      undefined,
      { key: 'sso' }
    );
  }

  async function refreshReview(name: string) {
    await refreshAction.run(
      () => reviewMCPExecutable(name),
      (loaded) => {
        review = loaded;
      },
      { key: 'refresh' }
    );
  }
</script>

{#if canManage}
  <section class="card stack-card" aria-labelledby="mcp-executables-heading">
    <header>
      <h2 id="mcp-executables-heading">Native MCP executables</h2>
      <StatusBadge label="Experimental" tone="warning" />
    </header>
    {#if mcpAction.error}<Callout tone="danger">{mcpAction.error}</Callout>{/if}
    {#if refreshAction.error}<Callout tone="danger">
        Status refresh failed. {refreshAction.error}
        {#snippet actions()}<Button
            small
            disabled={busy}
            busy={refreshAction.busy}
            onclick={() => review && refreshReview(review.name)}
          >
            Retry status refresh
          </Button>{/snippet}
      </Callout>{/if}
    <QueryView
      query={files}
      loading="Loading installed executables"
      failure={errorMessage(files.error)}
      emptyWhen={files.data?.enabled === true && !files.data.items.length}
    >
      {#snippet empty()}
        <EmptyState title="No executables">
          Install trusted native MCP executables in the configured gateway directory to review and permit them here.
        </EmptyState>
      {/snippet}
      {#if files.data && !files.data.enabled}
        <p class="section-help">
          The deployment must set <code>OLP_MCP_EXECUTABLE_DIR</code> before installed native MCP executables are available
        </p>
      {:else if files.data}
        <p class="section-help">Runs with gateway OS privileges. Permit only trusted builds.</p>
        <QueryTable
          emptyText="Register an executable to make its tools available."
          rows={files.data.items}
          key={(file) => file.name}
          label="MCP executables"
          columns={['Executable', 'SHA-256', 'Size', 'Action']}
        >
          {#snippet row(file)}
            <td><code>{file.name}</code></td><td>
              <TruncatedValue value={file.digest} display={shortDigest(file.digest)} label="SHA-256 digest" mono />
            </td><td>{formatBytes(file.size_bytes)}</td><td>
              <Button
                busy={mcpAction.key === 'inspect'}
                small
                disabled={busy}
                srContext={file.name}
                onclick={() => inspect(file.name)}
              >
                Review MCP executable
              </Button>
            </td>
          {/snippet}
        </QueryTable>
      {/if}
    </QueryView>
    {#if review}
      <section class="review">
        <h3>Review {review.name}</h3>
        <p><code>{review.digest}</code></p>
        {#if review.permitted}<p role="status">This digest is permitted for MCP execution</p>
          <div class="form-actions">
            <ConfirmAction
              danger
              label="Revoke MCP permission"
              description={`Revoke native execution permission for ${review.name} (${shortDigest(review.digest)}). Servers using this digest will no longer be permitted to run.`}
              identity={`${review.name}:${review.digest}`}
              disabled={busy}
              run={async () => {
                if (!review) return;
                refreshAction.dismiss();
                await revokeMCPExecutable(review);
              }}
              done={async () => {
                if (!review) return;
                const name = review.name;
                review = { ...review, permitted: false };
                acknowledged = false;
                notify('MCP permission was revoked');
                await refreshReview(name);
              }}
            />
          </div>
        {:else}
          <label class="check-field">
            <input
              type="checkbox"
              checked={acknowledged}
              onchange={(event) => (acknowledged = event.currentTarget.checked)}
            /> I understand this executable runs natively with the gateway's privileges
          </label>
          <p class="section-help">Requires recent authentication.</p>
          <div class="form-actions">
            <Button
              variant="primary"
              disabled={busy || !acknowledged}
              busy={mcpAction.key === 'permit' || mcpAction.key === 'identity'}
              onclick={permit}
            >
              Permit MCP executable
            </Button>
          </div>
        {/if}
      </section>
    {/if}
  </section>
{/if}

{#if reauthenticating}<ReauthenticateDialog
    title="Permit native MCP execution"
    description="Confirm your identity to permit this exact executable digest"
    {busy}
    error={mcpAction.error}
    onOidc={singleSignOn ? singleSignOnIdentity : undefined}
    onConfirm={confirm}
    onCancel={() => (reauthenticating = false)}
  />{/if}

<style>
  header {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: var(--space);
  }
  .review {
    display: grid;
    min-width: 0;
    gap: 0.75rem;
    padding-top: var(--space);
    border-top: 1px solid var(--border-hairline);
  }
</style>
