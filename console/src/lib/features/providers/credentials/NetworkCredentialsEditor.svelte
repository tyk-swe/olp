<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Advanced from '#lib/components/Advanced.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { createQuery } from '@tanstack/svelte-query';
  import { providerKeys } from '#lib/domain/providers/providerKeys.js';
  import {
    networkCredentialPath,
    type ConfigurationDraft
  } from '#lib/features/providers/configuration/configurationDraft.svelte.js';
  import type { ProviderEditor } from '#lib/features/providers/providerEditor.svelte.js';
  import { listNetworkCredentials } from '#lib/features/providers/configuration/providerProfiles.js';
  import { formatDate } from '#lib/format.js';

  let {
    editor,
    draft,
    disabled,
    onChange
  }: { editor: ProviderEditor; draft: ConfigurationDraft; disabled: boolean; onChange: () => void } = $props();
  const editorView = $derived(editor.view);
  const provider = $derived(editor.snapshot.data?.provider);
  let secret = $state('');
  const editingDisabled = $derived(disabled || editorView.refreshPending);
  const credentials = createQuery(() => ({
    queryKey: providerKeys.networkCredentials(provider?.id ?? ''),
    queryFn: ({ signal }) => listNetworkCredentials(provider?.id ?? '', signal),
    enabled: Boolean(provider)
  }));
  const selected = $derived(draft.text(networkCredentialPath));
  const missing = $derived(selected && !credentials.data?.some((credential) => credential.id === selected));
  const credentialOptions = $derived([
    ...(missing ? [{ value: selected, label: 'Saved reference unavailable', disabled: false }] : []),
    ...(credentials.data ?? []).map((credential) => ({
      value: credential.id,
      label: `Version ${credential.version}${credential.revoked_at ? ' · revoked' : ''}`,
      disabled: Boolean(credential.revoked_at)
    }))
  ]);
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

<div class="network-credentials stack">
  {#if editorView.refreshPending}
    <Callout tone="warning">
      <p role="status">The network credential change succeeded. Refresh the view before another change.</p>
      {#snippet actions()}<Button small {disabled} onclick={editor.retryRefresh}>Retry refresh</Button>{/snippet}
    </Callout>
  {/if}
  <SelectField
    label="Network credential"
    value={selected}
    disabled={editingDisabled}
    onchange={(event) => {
      draft.set(networkCredentialPath, event.currentTarget.value || undefined);
      onChange();
    }}
    placeholder="No proxy or client-certificate credential"
    options={credentialOptions}
    hint="Only unrevoked credentials owned by this connection can be selected. Values are encrypted and never returned."
  />
  {#if credentials.isError}<p class="inline-problem" role="alert">
      Network credentials could not be loaded. <Button onclick={() => credentials.refetch()}>Retry</Button>
    </p>{/if}
  <Advanced label="Add or revoke network credentials">
    <p class="muted">
      Store proxy authentication or a matching client certificate and key as a new encrypted version. Public trust roots
      belong in the connection fields.
    </p>
    <TextareaField
      label="Network credential JSON (write only)"
      hint="Encrypted on save and never returned. Supports multiline PEM certificates and keys."
      class="mono"
      rows={6}
      bind:value={secret}
      autocomplete="off"
      spellcheck="false"
      disabled={editingDisabled}
    />
    <Button class="self-start" onclick={create} disabled={editingDisabled || !secret}>
      Store and select network credential
    </Button>
    {#each credentials.data ?? [] as credential (credential.id)}<div class="credential-row">
        <span>
          Version {credential.version} · {formatDate(credential.created_at)}{credential.revoked_at ? ' · revoked' : ''}
        </span>{#if !credential.revoked_at}<Button
            variant="danger"
            small
            disabled={editingDisabled}
            onclick={() => revoke(credential.id)}
          >
            Revoke version {credential.version}
          </Button>{/if}
      </div>{/each}
  </Advanced>
</div>

<style>
  .credential-row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 1rem;
    justify-content: space-between;
  }
</style>
