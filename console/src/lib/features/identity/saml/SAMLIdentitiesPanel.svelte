<script lang="ts">
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import Button from '#lib/components/Button.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import QueryView from '#lib/components/QueryView.svelte';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { page } from '$app/state';
  import { errorMessage } from '#lib/management/http.js';
  import { authLifecycle } from '#lib/session/lifecycle.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { profileKeys } from '#lib/domain/profile/api.js';
  import { beginIdentityReauthentication } from '../profile/api';
  import { reauthenticateWithPassword } from '../profile/reauthentication.js';
  import { listSAMLIdentities, beginSAMLLink, unlinkSAML } from './api';
  type SamlOutcome = { redirect: string } | { unlinked: boolean };
  let { hasLocalPassword = false }: { hasLocalPassword?: boolean } = $props();
  const client = useQueryClient();
  const identities = createQuery(() => ({
    queryKey: profileKeys.saml(),
    queryFn: ({ signal }) => listSAMLIdentities(signal)
  }));
  const saml = useAction();
  let password = $state('');
  async function act(kind: 'saml_link' | 'saml_unlink', id?: string) {
    await saml.run(
      async (): Promise<SamlOutcome> => {
        const verified =
          page.url.searchParams.get('reauthenticated') === kind &&
          (kind === 'saml_link' || page.url.searchParams.get('resource_id') === id);
        if (!verified) {
          if (hasLocalPassword) {
            await reauthenticateWithPassword(password, kind, id);
            password = '';
          } else {
            return { redirect: await beginIdentityReauthentication(kind, id) };
          }
        }
        if (kind === 'saml_link') return { redirect: await beginSAMLLink() };
        if (id) {
          await unlinkSAML(id);
          return { unlinked: true };
        }
        return { unlinked: false };
      },
      async (outcome, current) => {
        if ('redirect' in outcome) {
          window.location.assign(outcome.redirect);
          return;
        }
        if (!outcome.unlinked) return;
        await authLifecycle.validateSession();
        await client.invalidateQueries({ queryKey: profileKeys.current() });
        if (!current()) return;
        notify('SAML identity unlinked. Previous sessions were revoked.');
      },
      { key: id ? `unlink-${id}` : 'link', fallback: 'The SAML identity operation could not be completed.' }
    );
  }
</script>

<section class="card stack-card" aria-label="SAML identities">
  <h2>Linked SAML identities</h2>
  <FormErrorSummary message={saml.error} flush />
  <QueryView
    query={identities}
    loading="Loading SAML identities…"
    failure={errorMessage(identities.error, 'SAML identities are unavailable.')}
    compact
  >
    {#if hasLocalPassword}<InputField
        label="Current password for SAML changes"
        type="password"
        autocomplete="current-password"
        bind:value={password}
        disabled={saml.busy}
      />{/if}
    {#each identities.data?.items ?? [] as identity (identity.id)}<div class="identity">
        <div>
          <strong>{identity.email_at_link}</strong>
          <small>{identity.issuer}</small>
          <small>Subject: {identity.subject}</small>
        </div>
        <Button
          small
          type="submit"
          busy={saml.key === `unlink-${identity.id}`}
          disabled={saml.busy}
          srContext={identity.email_at_link ?? identity.issuer}
          onclick={() => act('saml_unlink', identity.id)}
        >
          Unlink SAML identity
        </Button>
      </div>{:else}<p class="section-help">No SAML identities linked.</p>{/each}
    {#if identities.data?.linking_available}<Button
        type="submit"
        busy={saml.key === 'link'}
        disabled={saml.busy}
        onclick={() => act('saml_link')}
      >
        Link SAML identity
      </Button>{/if}
  </QueryView>
</section>

<style>
  .identity {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: var(--space);
    padding-top: 0.75rem;
    border-top: 1px solid var(--border-hairline);
  }

  .identity > div {
    display: grid;
    min-width: 0;
    gap: 0.125rem;
  }

  small {
    color: var(--foreground-muted);
    overflow-wrap: anywhere;
  }
</style>
