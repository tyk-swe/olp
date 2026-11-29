<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { createQuery } from '@tanstack/svelte-query';
  import { providerKeys } from '#lib/domain/providers/providerKeys.js';
  import {
    networkCredentialPath,
    type ConfigurationDraft
  } from './configurationDraft.svelte';
  import type { ProviderEditor } from './providerEditor.svelte';
  import { listNetworkCredentials } from './providerProfiles';
  import { formatDate } from '#lib/format.js';

  let {
    editor,
    draft,
    idPrefix,
    disabled,
    onChange
  }: {
    editor: ProviderEditor;
    draft: ConfigurationDraft;
    idPrefix: string;
    disabled: boolean;
    onChange: () => void;
  } = $props();
  const editorView = $derived(editor.view);
  const provider = $derived(editor.snapshot.data?.provider);
  let secret = $state('');
  const editingDisabled = $derived(disabled || editorView.refreshPending);
  usePrincipalLifetime(() => {
    secret = '';
  });
  const credentials = createQuery(() => ({
    queryKey: providerKeys.networkCredentials(provider?.id ?? ''),
    queryFn: ({ signal }) => listNetworkCredentials(provider?.id ?? '', signal),
    enabled: Boolean(provider)
  }));
  const selected = $derived(draft.text(networkCredentialPath));
  const missing = $derived(
    selected &&
      !credentials.data?.some((credential) => credential.id === selected)
  );
  async function create() {
    if (editingDisabled) return;
    const submitted = secret;
    if (await editor.stageNetworkCredential(submitted)) {
      if (secret === submitted) secret = '';
    }
  }
  async function revoke(id: string) {
    if (editingDisabled) return;
    if (
      !(await confirmAction({
        title: 'Revoke this network credential?',
        body: 'Provider revisions that use it stop sending requests right away.',
        confirmLabel: 'Revoke',
        danger: true
      }))
    )
      return;
    await editor.revokeNetworkCredential(id);
  }
</script>

<div class="network-credentials">
  {#if editorView.refreshPending}
    <Callout tone="warning">
      <p role="status">
        The network credential change succeeded. Refresh the view before another
        change.
      </p>
      {#snippet actions()}<button
          type="button"
          class="button button-secondary button-sm"
          {disabled}
          onclick={editor.retryRefresh}
        >
          Retry refresh
        </button>{/snippet}
    </Callout>
  {/if}
  <div class="form-field">
    <label for={`${idPrefix}-credential`}>Network credential</label>
    <select
      id={`${idPrefix}-credential`}
      value={selected}
      disabled={editingDisabled}
      onchange={(event) => {
        draft.set(
          networkCredentialPath,
          event.currentTarget.value || undefined
        );
        onChange();
      }}
    >
      <option value="">No proxy or client-certificate credential</option>
      {#if missing}<option value={selected}>
          Saved reference unavailable
        </option>{/if}
      {#each credentials.data ?? [] as credential (credential.id)}<option
          value={credential.id}
          disabled={Boolean(credential.revoked_at)}
        >
          Version {credential.version}{credential.revoked_at
            ? ' · revoked'
            : ''}
        </option>{/each}
    </select>
    <small>
      Only unrevoked credentials owned by this connection can be selected.
      Values are encrypted and never returned.
    </small>
  </div>
  {#if credentials.isError}<p class="inline-problem" role="alert">
      Network credentials could not be loaded. <button
        class="button button-secondary"
        type="button"
        onclick={() => credentials.refetch()}
      >
        Retry
      </button>
    </p>{/if}
  <Advanced label="Add or revoke network credentials">
    <p class="muted">
      Store proxy authentication or a matching client certificate and key as a
      new encrypted version. Public trust roots belong in the connection fields.
    </p>
    <div class="form-field">
      <label for={`${idPrefix}-secret`}>
        Network credential JSON (write only)
      </label><input
        id={`${idPrefix}-secret`}
        type="password"
        bind:value={secret}
        autocomplete="new-password"
        spellcheck="false"
        maxlength="65536"
        disabled={editingDisabled}
      />
    </div>
    <button
      class="button button-secondary store"
      type="button"
      onclick={create}
      disabled={editingDisabled || !secret}
    >
      Store and select network credential
    </button>
    {#each credentials.data ?? [] as credential (credential.id)}<div
        class="credential-row"
      >
        <span>
          Version {credential.version} · {formatDate(
            credential.created_at
          )}{credential.revoked_at ? ' · revoked' : ''}
        </span>{#if !credential.revoked_at}<button
            class="button button-danger button-sm"
            type="button"
            disabled={editingDisabled}
            onclick={() => revoke(credential.id)}
          >
            Revoke version {credential.version}
          </button>{/if}
      </div>{/each}
  </Advanced>
</div>

<style>
  .network-credentials {
    display: grid;
    gap: var(--space);
  }

  .credential-row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 1rem;
    justify-content: space-between;
  }

  .store {
    justify-self: start;
  }
</style>
