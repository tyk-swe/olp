<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Advanced from '#lib/components/Advanced.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import JsonField from '#lib/components/JsonField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { parseJsonObject } from '#lib/editing/json.js';
  import { createQuery } from '@tanstack/svelte-query';
  import { providerKeys } from '#lib/domain/providers/api.js';
  import {
    networkCredentialPath,
    type ConfigurationDraft
  } from '#lib/features/providers/configuration/configurationDraft.svelte.js';
  import type { ProviderEditor } from '#lib/features/providers/providerEditor.svelte.js';
  import { listNetworkCredentials } from '#lib/features/providers/configuration/providerProfiles.js';
  import { formatDate } from '#lib/format.js';

  const uid = $props.id();
  let {
    editor,
    draft,
    disabled,
    onChange
  }: { editor: ProviderEditor; draft: ConfigurationDraft; disabled: boolean; onChange: () => void } = $props();
  const editorView = $derived(editor.view);
  const provider = $derived(editor.snapshot.data?.provider);
  let secret = $state('');
  let proxyAuth = $state('');
  let showProxyAuth = $state(false);
  let clientCertPem = $state('');
  let clientKeyPem = $state('');
  let lastSyncedJson = '';
  let certFileInput: HTMLInputElement | undefined = $state();
  let keyFileInput: HTMLInputElement | undefined = $state();

  const parsedObject = $derived(parseJsonObject(secret));
  const invalidJson = $derived(Boolean(secret.trim()) && parsedObject === null);
  const certId = `${uid}-client-cert-pem`;
  const keyId = `${uid}-client-key-pem`;
  const keyHintId = `${uid}-client-key-pem-hint`;

  function syncFieldsFromJson(jsonText: string) {
    const obj = parseJsonObject(jsonText);
    if (!obj) return;
    proxyAuth = typeof obj.proxy_auth === 'string' ? obj.proxy_auth : '';
    clientCertPem = typeof obj.client_cert_pem === 'string' ? obj.client_cert_pem : '';
    clientKeyPem = typeof obj.client_key_pem === 'string' ? obj.client_key_pem : '';
  }

  $effect(() => {
    if (secret !== lastSyncedJson) {
      lastSyncedJson = secret;
      if (secret.trim()) {
        syncFieldsFromJson(secret);
      } else {
        proxyAuth = '';
        clientCertPem = '';
        clientKeyPem = '';
      }
    }
  });

  function updateField(key: 'proxy_auth' | 'client_cert_pem' | 'client_key_pem', next: string) {
    if (key === 'proxy_auth') proxyAuth = next;
    else if (key === 'client_cert_pem') clientCertPem = next;
    else clientKeyPem = next;

    const base = parseJsonObject(secret) ?? {};
    const merged: Record<string, unknown> = { ...base };
    if (next) merged[key] = next;
    else delete merged[key];

    const serialized = Object.keys(merged).length > 0 ? JSON.stringify(merged, null, 2) : '';
    lastSyncedJson = serialized;
    secret = serialized;
  }

  async function importPemFile(
    key: 'client_cert_pem' | 'client_key_pem',
    event: Event & { currentTarget: HTMLInputElement }
  ) {
    const input = event.currentTarget;
    const file = input.files?.[0];
    input.value = '';
    if (!file || disabled) return;
    const text = await file.text();
    updateField(key, text);
  }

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
    if (disabled) return;
    const submitted = secret;
    if (await editor.stageNetworkCredential(submitted)) {
      if (secret === submitted) {
        lastSyncedJson = '';
        secret = '';
        proxyAuth = '';
        clientCertPem = '';
        clientKeyPem = '';
        showProxyAuth = false;
      }
    }
  }
  async function revoke(id: string) {
    if (disabled) return;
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
      <p role="status">The network credential change succeeded. The view may be out of date.</p>
      {#snippet actions()}<Button small {disabled} onclick={editor.retryRefresh}>Retry refresh</Button>{/snippet}
    </Callout>
  {/if}
  <SelectField
    label="Network credential"
    value={selected}
    {disabled}
    onchange={(event) => {
      draft.set(networkCredentialPath, event.currentTarget.value || undefined);
      onChange();
    }}
    placeholder="No proxy or client-certificate credential"
    options={credentialOptions}
    hint="Write-only."
  />
  {#if credentials.isError}<p class="inline-problem" role="alert">
      Network credentials could not be loaded. <Button onclick={() => credentials.refetch()}>Retry</Button>
    </p>{/if}
  <Advanced label="Add or revoke network credentials">
    {#if invalidJson}
      <p class="json-notice">Fix the JSON in Edit as JSON to resume editing fields here.</p>
    {:else}
      <FormField label="Proxy authentication">
        {#snippet control(attributes)}
          <div class="secret-input-row">
            <input
              {...attributes}
              type={showProxyAuth ? 'text' : 'password'}
              value={proxyAuth}
              placeholder="user:pass@proxy"
              autocomplete="off"
              spellcheck="false"
              {disabled}
              oninput={(event) => updateField('proxy_auth', event.currentTarget.value)}
            />
            <Button
              small
              {disabled}
              aria-label={showProxyAuth ? 'Hide proxy authentication' : 'Show proxy authentication'}
              onclick={() => (showProxyAuth = !showProxyAuth)}
            >
              {showProxyAuth ? 'Hide' : 'Show'}
            </Button>
          </div>
        {/snippet}
      </FormField>

      <div class="pem-field">
        <div class="pem-header">
          <label for={certId}>Client certificate (PEM)</label>
          <Button small {disabled} srContext="for client certificate" onclick={() => certFileInput?.click()}>
            Import .pem
          </Button>
          <input
            bind:this={certFileInput}
            type="file"
            accept=".pem,.crt"
            hidden
            {disabled}
            onchange={(event) => void importPemFile('client_cert_pem', event)}
          />
        </div>
        <TextareaField
          inline
          id={certId}
          label="Client certificate (PEM)"
          class="mono"
          rows={5}
          placeholder="-----BEGIN CERTIFICATE-----"
          autocomplete="off"
          spellcheck="false"
          {disabled}
          value={clientCertPem}
          oninput={(event) => updateField('client_cert_pem', event.currentTarget.value)}
        />
      </div>

      <div class="pem-field">
        <div class="pem-header">
          <label for={keyId}>Client private key (PEM)</label>
          <Button small {disabled} srContext="for client private key" onclick={() => keyFileInput?.click()}>
            Import .pem
          </Button>
          <input
            bind:this={keyFileInput}
            type="file"
            accept=".pem,.key"
            hidden
            {disabled}
            onchange={(event) => void importPemFile('client_key_pem', event)}
          />
        </div>
        <TextareaField
          inline
          id={keyId}
          label="Client private key (PEM)"
          aria-describedby={keyHintId}
          class="mono"
          rows={4}
          placeholder="-----BEGIN PRIVATE KEY-----"
          autocomplete="off"
          spellcheck="false"
          {disabled}
          value={clientKeyPem}
          oninput={(event) => updateField('client_key_pem', event.currentTarget.value)}
        />
        <small id={keyHintId} class="pem-hint">Write-only; newlines are escaped automatically.</small>
      </div>
    {/if}

    <Advanced label="Edit as JSON" defer={false}>
      <JsonField
        label="Network credential JSON (write only)"
        rootType="object"
        hint="Write-only; supports multiline PEM and custom keys."
        template={'{\n  "proxy_auth": "",\n  "client_cert_pem": "",\n  "client_key_pem": ""\n}'}
        rows={6}
        bind:value={secret}
        autocomplete="off"
        {disabled}
      />
    </Advanced>

    <Button variant="primary" class="self-start" onclick={create} disabled={disabled || !secret.trim()}>
      Store and select network credential
    </Button>
    {#each credentials.data ?? [] as credential (credential.id)}<div class="credential-row">
        <span>
          Version {credential.version} · {formatDate(credential.created_at)}{credential.revoked_at ? ' · revoked' : ''}
        </span>{#if !credential.revoked_at}<Button
            variant="danger"
            small
            {disabled}
            onclick={() => revoke(credential.id)}
          >
            Revoke version {credential.version}
          </Button>{/if}
      </div>{/each}
  </Advanced>
</div>

<style>
  .secret-input-row {
    display: flex;
    align-items: center;
    gap: var(--space-tight);
    min-width: 0;
  }

  .secret-input-row input {
    flex: 1 1 auto;
    min-width: 0;
  }

  .pem-field {
    display: grid;
    gap: 0.375rem;
  }

  .pem-header {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-tight);
  }

  .pem-header label {
    font-size: var(--text-body-sm);
    font-weight: 500;
  }

  .pem-hint,
  .json-notice {
    margin: 0;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }

  .credential-row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 1rem;
    justify-content: space-between;
  }
</style>
