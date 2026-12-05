<script lang="ts">
  import { onMount } from 'svelte';
  import { goto } from '$app/navigation';
  import { resolve } from '$app/paths';
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { createQuery } from '@tanstack/svelte-query';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { errorMessage } from '#lib/management/http.js';
  import { formatBytes, shortDigest } from '#lib/format.js';
  import ReadOnlyNote from '#lib/components/ReadOnlyNote.svelte';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { listOidcIdentities } from '#lib/domain/profile/api.js';
  import { beginIdentityReauthentication } from '#lib/features/identity/profile/api.js';
  import ReauthenticateDialog from '#lib/features/identity/profile/ReauthenticateDialog.svelte';
  import { reauthenticateWithPassword } from '#lib/features/identity/profile/reauthentication.js';
  import { agentKeys } from './agentKeys';
  import {
    listMCPExecutables,
    reviewMCPExecutable,
    permitMCPExecutable,
    revokeMCPExecutable,
    needsReauthentication,
    type MCPExecutablePermission
  } from './executables/api';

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

  usePrincipalLifetime(() => {
    review = null;
    acknowledged = false;
    reauthenticating = false;
    singleSignOn = false;
  });

  onMount(() => {
    const search = new URLSearchParams(window.location.search);
    if (search.get('reauthenticated') === 'mcp_executable_permit') {
      goto(resolve('mcp-servers'), { shallow: true, replace: true });
      notify(
        'Identity verified. Review the executable and permit it within five minutes.'
      );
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
        if (identities.has_local_password)
          return { kind: 'password' as const, identities };
        return {
          kind: 'sso' as const,
          redirect: await beginIdentityReauthentication('mcp_executable_permit')
        };
      },
      (result) => {
        if (result.kind === 'password') {
          singleSignOn =
            result.identities.oidc_reauthentication_available === true;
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
    const ok = await mcpAction.run(
      () => reauthenticateWithPassword(password, 'mcp_executable_permit'),
      undefined,
      { key: 'confirm' }
    );
    if (!ok) return;
    reauthenticating = false;
    await permit();
  }

  async function singleSignOnIdentity() {
    await mcpAction.run(
      async () => {
        window.location.assign(
          await beginIdentityReauthentication('mcp_executable_permit')
        );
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

  async function revoke() {
    const selected = review;
    if (!selected) return;
    refreshAction.dismiss();
    const ok = await mcpAction.run(
      () => revokeMCPExecutable(selected),
      () => {
        review = { ...selected, permitted: false };
        acknowledged = false;
        notify('MCP permission was revoked');
      },
      { key: 'revoke' }
    );
    if (ok) await refreshReview(selected.name);
  }
</script>

<section class="card stack-card" aria-labelledby="mcp-executables-heading">
  <header>
    <h2 id="mcp-executables-heading">Native MCP executables</h2>
    <span class="badge warning">Experimental</span>
  </header>
  {#if !canManage}
    <ReadOnlyNote>
      Only an owner can review, permit or revoke native MCP executable digests
    </ReadOnlyNote>
  {:else}
    {#if mcpAction.error}<Callout tone="danger">{mcpAction.error}</Callout>{/if}
    {#if refreshAction.error}<Callout tone="danger">
        Status refresh failed. {refreshAction.error}
        {#snippet actions()}<button
            class="button button-secondary button-sm"
            type="button"
            disabled={busy}
            onclick={() => review && refreshReview(review.name)}
          >
            Retry status refresh
          </button>{/snippet}
      </Callout>{/if}
    <QueryView
      query={files}
      loading="Loading installed executables"
      failure={errorMessage(files.error)}
      emptyWhen={files.data?.enabled === true && !files.data.items.length}
    >
      {#snippet empty()}
        <EmptyState title="No executables">
          No executables are installed in the deployment directory
        </EmptyState>
      {/snippet}
      {#if files.data && !files.data.enabled}
        <p class="section-help">
          The deployment must set <code>OLP_MCP_EXECUTABLE_DIR</code> before installed
          native MCP executables are available
        </p>
      {:else if files.data}
        <p class="section-help">
          These processes run with the gateway's operating system privileges and
          can access its files and network. Review and permit only a build you
          trust. Registration alone does not permit execution
        </p>
        <ScrollTable label="MCP executables">
          <table class="data-table">
            <thead>
              <tr>
                <th>Executable</th><th>SHA-256</th><th>Size</th><th>Action</th>
              </tr>
            </thead><tbody>
              {#each files.data.items as file (file.name)}<tr>
                  <td><code>{file.name}</code></td><td>
                    <code title={file.digest}>{shortDigest(file.digest)}</code>
                  </td><td>{formatBytes(file.size_bytes)}</td><td>
                    <button
                      class="button button-secondary button-sm"
                      type="button"
                      disabled={busy}
                      onclick={() => inspect(file.name)}
                    >
                      Review MCP executable
                    </button>
                  </td>
                </tr>{/each}
            </tbody>
          </table>
        </ScrollTable>
      {/if}
    </QueryView>
    {#if review}
      <section class="review">
        <h3>Review {review.name}</h3>
        <p>Metadata review does not start the executable</p>
        <p><code>{review.digest}</code></p>
        {#if review.permitted}<p role="status">
            This digest is permitted for MCP execution
          </p>
          <div class="form-actions">
            <button
              class="button button-danger"
              type="button"
              disabled={busy}
              onclick={revoke}
            >
              Revoke MCP permission
            </button>
          </div>
        {:else}
          <label class="check-field">
            <input
              type="checkbox"
              checked={acknowledged}
              onchange={(event) => (acknowledged = event.currentTarget.checked)}
            /> I understand this executable runs natively with the gateway's privileges
          </label>
          <p class="section-help">
            Permission requires recent authentication. After single sign-on,
            review this executable again and choose Permit
          </p>
          <div class="form-actions">
            <button
              class="button button-primary"
              type="button"
              disabled={busy || !acknowledged}
              onclick={permit}
            >
              Permit MCP executable
            </button>
          </div>
        {/if}
      </section>
    {/if}
  {/if}
</section>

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
  code {
    overflow-wrap: anywhere;
  }
</style>
