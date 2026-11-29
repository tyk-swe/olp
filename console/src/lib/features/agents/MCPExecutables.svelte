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
  import { writable } from 'svelte/store';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { readResult } from '#lib/editing/result.js';
  import { errorMessage } from '#lib/management/http.js';
  import { formatBytes, shortDigest } from '#lib/format.js';
  import ReadOnlyNote from '#lib/components/ReadOnlyNote.svelte';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { listOidcIdentities } from '#lib/domain/profile/api.js';
  import {
    beginIdentityReauthentication,
    ReauthenticateDialog,
    reauthenticateWithPassword
  } from '#lib/features/identity/index.js';
  import { agentKeys } from './agentKeys';
  import {
    listMCPExecutables,
    reviewMCPExecutable,
    permitMCPExecutable,
    revokeMCPExecutable,
    needsReauthentication,
    type MCPExecutablePermission
  } from './api';

  const access = useRole();
  const canManage = $derived(access.allows('GET /api/v1/mcp-executables'));
  const files = createQuery(() => ({
    queryKey: agentKeys.mcpExecutables(),
    queryFn: ({ signal }) => listMCPExecutables(signal),
    enabled: canManage
  }));

  type State = Readonly<{
    review: MCPExecutablePermission | null;
    acknowledged: boolean;
    notice: string;
    problem: string;
    refreshProblem: string;
    reauthenticating: boolean;
    singleSignOn: boolean;
  }>;
  const panel = writable<State>({
    review: null,
    acknowledged: false,
    notice: '',
    problem: '',
    refreshProblem: '',
    reauthenticating: false,
    singleSignOn: false
  });
  function patch(update: Partial<State>) {
    panel.update((current) => ({ ...current, ...update }));
  }

  onMount(() => {
    const search = new URLSearchParams(window.location.search);
    if (search.get('reauthenticated') === 'mcp_executable_permit') {
      goto(resolve('mcp-servers'), { shallow: true, replace: true });
      patch({
        notice:
          'Identity verified. Review the executable and permit it within five minutes.'
      });
    }
  });

  const mcpAction = useAction();
  let readBusy = $state(false);
  const busy = $derived(readBusy || mcpAction.busy);

  async function inspect(name: string) {
    patch({ problem: '', refreshProblem: '', acknowledged: false });
    readBusy = true;
    const result = await readResult(() => reviewMCPExecutable(name));
    readBusy = false;
    if (result.ok) patch({ review: result.value });
    else patch({ problem: errorMessage(result.error) });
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
      (result, current) => {
        if (!current()) return;
        if (result.kind === 'password') {
          patch({
            singleSignOn:
              result.identities.oidc_reauthentication_available === true,
            reauthenticating: true
          });
          return;
        }
        window.location.assign(result.redirect);
      },
      { key: 'identity', failure: (failure) => errorMessage(failure) }
    );
    patch({ problem: mcpAction.error });
  }

  async function permit() {
    const selected = $panel.review;
    if (!selected || !$panel.acknowledged) return;
    patch({ problem: '', notice: '' });
    let failureCause: unknown;
    const committed = await mcpAction.run(
      () => permitMCPExecutable(selected),
      (review, current) => {
        if (!current()) return;
        patch({ review, acknowledged: false });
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
      return;
    }
    patch({ problem: mcpAction.error });
  }

  async function confirm(password: string) {
    patch({ problem: '' });
    const ok = await mcpAction.run(
      () => reauthenticateWithPassword(password, 'mcp_executable_permit'),
      undefined,
      { key: 'confirm', failure: (cause) => errorMessage(cause) }
    );
    if (!ok) {
      patch({ problem: mcpAction.error });
      return;
    }
    patch({ reauthenticating: false });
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
      { key: 'sso', failure: (cause) => errorMessage(cause) }
    );
    patch({ problem: mcpAction.error });
  }

  async function refreshReview(name: string) {
    patch({ refreshProblem: '' });
    readBusy = true;
    const result = await readResult(() => reviewMCPExecutable(name));
    readBusy = false;
    if (result.ok) patch({ review: result.value });
    else patch({ refreshProblem: errorMessage(result.error) });
  }

  async function revoke() {
    const selected = $panel.review;
    if (!selected) return;
    patch({ problem: '', refreshProblem: '' });
    const ok = await mcpAction.run(
      () => revokeMCPExecutable(selected),
      async (_, current) => {
        if (!current()) return;
        patch({
          review: { ...selected, permitted: false },
          acknowledged: false
        });
        notify('MCP permission was revoked');
      },
      { key: 'revoke', failure: (cause) => errorMessage(cause) }
    );
    if (!ok) {
      patch({ problem: mcpAction.error });
      return;
    }
    await refreshReview(selected.name);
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
    {#if $panel.notice}<Callout tone="success">{$panel.notice}</Callout>{/if}
    {#if $panel.problem}<Callout tone="danger">{$panel.problem}</Callout>{/if}
    {#if $panel.refreshProblem}<Callout tone="danger">
        Status refresh failed. {$panel.refreshProblem}
        {#snippet actions()}<button
            class="button button-secondary button-sm"
            type="button"
            disabled={busy}
            onclick={() => $panel.review && refreshReview($panel.review.name)}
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
    {#if $panel.review}
      <section class="review">
        <h3>Review {$panel.review.name}</h3>
        <p>Metadata review does not start the executable</p>
        <p><code>{$panel.review.digest}</code></p>
        {#if $panel.review.permitted}<p role="status">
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
              checked={$panel.acknowledged}
              onchange={(event) =>
                patch({ acknowledged: event.currentTarget.checked })}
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
              disabled={busy || !$panel.acknowledged}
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

{#if $panel.reauthenticating}<ReauthenticateDialog
    title="Permit native MCP execution"
    description="Confirm your identity to permit this exact executable digest"
    {busy}
    error={$panel.problem}
    onOidc={$panel.singleSignOn ? singleSignOnIdentity : undefined}
    onConfirm={confirm}
    onCancel={() => patch({ reauthenticating: false })}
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
