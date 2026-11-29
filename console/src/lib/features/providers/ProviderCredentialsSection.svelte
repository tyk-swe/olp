<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { captureResult } from '#lib/editing/result.js';
  import ExternalReferenceEditor from './ExternalReferenceEditor.svelte';
  import { parseExternalReference } from './externalReference';
  import { createQuery } from '@tanstack/svelte-query';
  import { errorMessage } from '#lib/management/http.js';
  import type {
    Provider,
    ProviderCredential,
    ProviderKindCapability
  } from '#lib/domain/providers/api.js';
  import type { ProviderEditor } from './providerEditor.svelte';
  import { formatDate } from '#lib/format.js';
  import { requiresCredential, requiresGrant } from './providerKindSpec';
  import { DISABLED_EDIT_NOTE, providerDisabled } from './providerReadiness';
  import { providerQueries } from '#lib/domain/providers/queries.js';
  let {
    current,
    providerSpec,
    editor
  }: {
    current: Provider;
    providerSpec: ProviderKindCapability | undefined;
    editor: ProviderEditor;
  } = $props();
  const editorView = $derived(editor.view);
  const busy = $derived(editorView.busy);
  const canManage = $derived(editor.canManage);
  const refreshPending = $derived(editorView.refreshPending);
  const editingLocked = $derived(providerDisabled(current));
  const credentials = createQuery(() =>
    providerQueries.credentials(current.id)
  );
  let credentialValue = $state('');
  let useExternal = $state(false);
  let externalValue = $state('');
  const rotateAction = useAction();
  usePrincipalLifetime(() => {
    credentialValue = externalValue = '';
    useExternal = false;
  });
  async function rotate(event: SubmitEvent) {
    event.preventDefault();
    if (
      !(useExternal ? externalValue : credentialValue) ||
      !canManage ||
      editingLocked ||
      refreshPending
    )
      return;
    const submitted = credentialValue;
    const external = externalValue;
    const parsed = useExternal
      ? captureResult(() => parseExternalReference(external))
      : null;
    if (parsed && !parsed.ok) {
      editor.reportError(errorMessage(parsed.error));
      return;
    }
    await rotateAction.run(
      () => editor.stageCredential(parsed?.ok ? parsed.value : submitted),
      (confirmed, current) => {
        if (!confirmed || !current()) return;
        if (credentialValue === submitted) credentialValue = '';
        if (externalValue === external) externalValue = '';
      },
      {
        failure: (error) => {
          editor.reportError(errorMessage(error));
          return '';
        }
      }
    );
  }
  async function revoke(credential: ProviderCredential) {
    if (refreshPending) return;
    if (
      !(await confirmAction({
        title: `Revoke credential version ${credential.version}?`,
        body: 'Requests that still use this version will fail. You can’t undo this.',
        confirmLabel: 'Revoke',
        danger: true
      }))
    )
      return;
    await editor.revokeCredential(credential);
  }
</script>

<section class="card editor" aria-labelledby="credential-heading">
  {#if refreshPending}
    <Callout tone="warning">
      The credential change succeeded. Refresh the view before another change.
      {#snippet actions()}<button
          type="button"
          class="button button-secondary button-sm"
          disabled={Boolean(busy)}
          onclick={editor.retryRefresh}
        >
          Retry refresh
        </button>{/snippet}
    </Callout>
  {/if}
  <div class="intro">
    <h2 id="credential-heading">Credential versions</h2>
    <p class="section-help">
      Secrets are never returned. A rotation selects a draft version and keeps
      certified capabilities, and the live credential stays in use until you
      test and activate.
    </p>
  </div>
  {#if providerSpec && requiresGrant(providerSpec, current.configuration.auth_mode)}
    <Callout title="Grant">
      There is no credential to paste. An operator signs in to the upstream
      account through the provider plugin and re-enrolls a slot from the
      credential pool.
    </Callout>
  {:else if providerSpec && !requiresCredential(providerSpec, current.configuration.auth_mode)}
    <Callout
      title={providerSpec.auth_modes.find(
        (auth) => auth.mode === current.configuration.auth_mode
      )?.label}
    >
      Identity is supplied by this deployment, so there is no encrypted
      credential version.
    </Callout>
  {:else}
    <form class="credential-form" onsubmit={rotate}>
      <label class="check-field">
        <input
          type="checkbox"
          bind:checked={useExternal}
          disabled={!canManage ||
            editingLocked ||
            refreshPending ||
            Boolean(busy)}
        />Use an external credential version
      </label>
      {#if useExternal}
        <ExternalReferenceEditor
          bind:value={externalValue}
          disabled={!canManage ||
            editingLocked ||
            refreshPending ||
            Boolean(busy)}
        />
      {:else}
        <div class="form-field">
          <label class="sr-only" for="rotation-secret">New credential</label>
          <input
            id="rotation-secret"
            type="password"
            autocomplete="new-password"
            bind:value={credentialValue}
            placeholder="New credential"
            disabled={!canManage ||
              editingLocked ||
              refreshPending ||
              Boolean(busy)}
          />
        </div>
      {/if}
      <button
        class="button button-secondary"
        type="submit"
        aria-busy={busy === 'rotate-credential'}
        disabled={!canManage ||
          !(useExternal ? externalValue : credentialValue) ||
          Boolean(busy) ||
          !providerSpec ||
          editingLocked ||
          refreshPending}
      >
        {busy === 'rotate-credential' ? 'Staging…' : 'Stage rotation'}
      </button>
    </form>
    {#if editingLocked}<p class="section-help">{DISABLED_EDIT_NOTE}</p>{/if}
  {/if}
  <QueryView query={credentials} loading="Loading versions…" compact>
    <ul>
      {#each credentials.data ?? [] as credential (credential.id)}{@const lapsed =
          credential.grant?.lapsed_at}
        <li>
          <span>
            <strong>
              Version {credential.version}
            </strong>{#if credential.external_reference}<small>
                {credential.external_reference.store} · pinned store version {credential
                  .external_reference.version}
              </small>{/if}<small>
              {formatDate(credential.created_at)}
            </small>{#if credential.grant}<small>
                Observed principal {credential.grant.principal}
              </small>{/if}{#if lapsed}<small>
                Grant lapsed {formatDate(lapsed)}. It can no longer be
                refreshed, so it serves no more.
              </small>{/if}
          </span><span
            class:success={credential.active && !lapsed}
            class:warning={credential.draft_selected &&
              !credential.active &&
              !lapsed}
            class:danger={Boolean(credential.revoked_at || lapsed)}
            class="badge"
          >
            {credential.revoked_at
              ? 'Revoked'
              : lapsed
                ? 'Grant lapsed'
                : credential.active && credential.draft_selected
                  ? 'Runtime active · draft selected'
                  : credential.active
                    ? 'Runtime active'
                    : credential.draft_selected
                      ? 'Pending activation'
                      : 'Retired'}
          </span>{#if canManage && lapsed && credential.draft_selected && !credential.revoked_at}<a
              class="button button-primary button-sm"
              href="#credential-pool-heading"
            >
              Re-enroll grant
            </a>{/if}{#if canManage && !credential.active && !credential.draft_selected && !credential.revoked_at}<button
              class="button button-secondary button-sm"
              type="button"
              onclick={() => revoke(credential)}
              disabled={Boolean(busy) || refreshPending}
            >
              Revoke
            </button>{/if}
        </li>{/each}
    </ul>
  </QueryView>
</section>

<style>
  .editor,
  .intro,
  .credential-form {
    display: grid;
    align-content: start;
    gap: var(--space);
  }

  .editor {
    padding: var(--pad-card);
  }

  .intro {
    gap: var(--space-tight);
  }

  .credential-form > button {
    justify-self: start;
  }

  small {
    color: var(--foreground-muted);
  }

  li {
    display: flex;
    flex-wrap: wrap;
    min-height: 3.5rem;
    align-items: center;
    gap: var(--space-tight);
    padding-block: var(--space-tight);
    border-top: 1px solid var(--border-hairline);
  }

  li > span:first-child {
    display: grid;
    margin-right: auto;
  }
</style>
