<script lang="ts">
  import InputField from '#lib/components/InputField.svelte';
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import ExternalReferenceEditor from './ExternalReferenceEditor.svelte';
  import { createQuery } from '@tanstack/svelte-query';
  import {
    type Provider,
    type ProviderCredential,
    type ProviderKindCapability,
    providerQueries
  } from '#lib/domain/providers/api.js';
  import type { ProviderEditor } from '#lib/features/providers/providerEditor.svelte.js';
  import { formatDate } from '#lib/format.js';
  import { requiresCredential, requiresGrant } from '#lib/features/providers/configuration/providerKindSpec.js';
  let {
    current,
    providerSpec,
    editor
  }: { current: Provider; providerSpec: ProviderKindCapability | undefined; editor: ProviderEditor } = $props();
  const editorView = $derived(editor.view);
  const busy = $derived(editorView.busy);
  const canManage = $derived(editor.canManage);
  const refreshPending = $derived(editorView.refreshPending);
  let opened = $state(false);
  const credentials = createQuery(() => ({ ...providerQueries.credentials(current.id), enabled: opened }));
  let credentialValue = $state('');
  let useExternal = $state(false);
  let externalValue = $state('');
  async function rotate(event: SubmitEvent) {
    event.preventDefault();
    if (!(useExternal ? externalValue : credentialValue) || !canManage) return;
    const saved = await editor.stageCredential(useExternal ? externalValue : credentialValue, useExternal);
    if (saved) {
      credentialValue = '';
      externalValue = '';
    }
  }
  async function revoke(credential: ProviderCredential) {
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

<section class="card editor stack" aria-labelledby="credential-heading">
  {#if refreshPending}
    <Callout tone="warning">
      The credential change succeeded. The view may be out of date.
      {#snippet actions()}<Button
          small
          busy={busy === 'refresh'}
          disabled={Boolean(busy)}
          onclick={editor.retryRefresh}
        >
          Retry refresh
        </Button>{/snippet}
    </Callout>
  {/if}
  <h2 id="credential-heading">Credentials</h2>
  {#if providerSpec && requiresGrant(providerSpec, current.configuration.auth_mode)}
    <Callout title="Grant">Sign in upstream to re-enroll a credential pool slot.</Callout>
  {:else if providerSpec && !requiresCredential(providerSpec, current.configuration.auth_mode)}
    <Callout title={providerSpec.auth_modes.find((auth) => auth.mode === current.configuration.auth_mode)?.label}>
      Uses the deployment’s workload identity.
    </Callout>
  {:else}
    <form class="credential-form stack" onsubmit={rotate}>
      <fieldset class="stack" disabled={Boolean(busy) || !canManage}>
        {#if !useExternal}
          <InputField
            label="Update API key"
            type="password"
            bind:value={credentialValue}
            error={editorView.fieldErrors.credential}
            autocomplete="new-password"
            placeholder="New API key"
          />
        {/if}
        <Advanced
          label="External secret reference"
          open={Boolean(editorView.fieldErrors.externalCredentialReference)}
          defer={false}
        >
          <CheckField label="Use an external secret store" bind:checked={useExternal} />
          {#if useExternal}<ExternalReferenceEditor
              bind:value={externalValue}
              error={editorView.fieldErrors.externalCredentialReference}
            />{/if}
        </Advanced>
        <Button
          variant="primary"
          type="submit"
          busy={busy === 'rotate-credential'}
          disabled={!canManage || !(useExternal ? externalValue : credentialValue) || Boolean(busy) || !providerSpec}
        >
          Update &amp; apply
        </Button>
      </fieldset>
    </form>
  {/if}
  <Advanced label="Credential versions" defer bind:opened>
    <QueryView query={credentials} loading="Loading versions…" compact>
      <ul>
        {#each credentials.data ?? [] as credential (credential.id)}{@const lapsed = credential.grant?.lapsed_at}
          <li>
            <span>
              <strong>
                Version {credential.version}
              </strong>{#if credential.external_reference}<small>
                  {credential.external_reference.store} · store version {credential.external_reference.version ||
                    'latest'}
                </small>{/if}<small>
                {formatDate(credential.created_at)}
              </small>{#if credential.grant}<small>
                  Observed principal {credential.grant.principal}
                </small>{/if}{#if lapsed}<small>
                  Grant lapsed {formatDate(lapsed)}. It can no longer be refreshed, so it serves no more.
                </small>{/if}
            </span><StatusBadge
              tone={credential.revoked_at || lapsed
                ? 'danger'
                : credential.active
                  ? 'success'
                  : credential.draft_selected
                    ? 'warning'
                    : 'neutral'}
              label={credential.revoked_at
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
            />{#if canManage && lapsed && credential.draft_selected && !credential.revoked_at}<a
                class="button button-primary button-sm"
                href="#credential-pool-heading"
              >
                Re-enroll grant <span class="sr-only">for credential {credential.id}</span>
              </a>{/if}{#if canManage && !credential.active && !credential.draft_selected && !credential.revoked_at}<Button
                small
                busy={busy === `revoke-${credential.id}`}
                srContext={`credential ${credential.id}`}
                onclick={() => revoke(credential)}
                disabled={Boolean(busy)}
              >
                Revoke
              </Button>{/if}
          </li>{/each}
      </ul>
    </QueryView>
  </Advanced>
</section>

<style>
  .editor {
    align-content: start;
    padding: var(--pad-card);
  }

  .credential-form {
    align-content: start;
  }

  .credential-form :global(.button) {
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
