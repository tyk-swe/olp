<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import type { OidcIdentityList } from '#lib/domain/profile/api.js';
  import { formatDate } from '#lib/format.js';
  import type { PendingIdentityAction } from '#lib/features/identity/profile/recentAuthentication.js';

  type Props = {
    identities: OidcIdentityList | undefined;
    pending: boolean;
    failed: boolean;
    pendingAction: PendingIdentityAction | undefined;
    busy: string;
    error: string;
    onRetry: () => void;
    onCompletePending: () => void | Promise<void>;
    onLink: () => void | Promise<void>;
    onUnlink: (id: string, issuer: string) => void | Promise<void>;
  };

  let { identities, pending, failed, pendingAction, busy, error, onRetry, onCompletePending, onLink, onUnlink }: Props =
    $props();
  const id = $props.id();
</script>

<section class="card stack-card oidc-panel" aria-labelledby="linked-identities-title">
  <h2 id="linked-identities-title">Linked OIDC identities</h2>
  {#if pending}
    <Skeleton label="Loading linked identities…" rows={2} />
  {:else if failed}
    <Callout tone="danger">
      Linked identities are unavailable.
      {#snippet actions()}<Button small onclick={onRetry}>Try again</Button>{/snippet}
    </Callout>
  {:else}
    {#if identities?.items.length}
      <ul class="identity-list">
        {#each identities.items as identity (identity.id)}
          <li>
            <div>
              <strong>{identity.email_at_link ?? 'OIDC identity'}</strong>
              <small>{identity.issuer}</small>
              <small>
                {identity.last_login_at
                  ? `Last used ${formatDate(identity.last_login_at)}`
                  : `Linked ${formatDate(identity.created_at)}`}
              </small>
            </div>
            <Button
              small
              busy={busy === identity.id}
              srContext={identity.email_at_link ?? identity.issuer}
              onclick={() => onUnlink(identity.id, identity.issuer)}
              disabled={!identity.can_unlink || Boolean(busy)}
              title={identity.can_unlink
                ? 'Unlink this identity'
                : 'Add another authentication method before unlinking'}
            >
              {busy === identity.id ? 'Unlinking…' : 'Unlink'}
            </Button>
          </li>
        {/each}
      </ul>
    {:else}
      <p class="section-help">No OIDC identity is linked to this account.</p>
    {/if}
    {#if pendingAction?.purpose === 'oidc_link'}
      <p class="section-help">
        Your fresh identity verification is ready. Confirm to continue to your identity provider.
      </p>
      <Button variant="primary" busy={busy === 'link'} onclick={onCompletePending} disabled={Boolean(busy)}>
        {busy === 'link' ? 'Redirecting…' : 'Confirm OIDC identity link'}
      </Button>
    {/if}
    {#if pendingAction?.purpose === 'oidc_unlink'}
      <p class="section-help">Your fresh identity verification is ready. Confirm the selected OIDC identity unlink.</p>
      <Button
        variant="danger"
        busy={busy === pendingAction.resourceId}
        onclick={onCompletePending}
        disabled={Boolean(busy)}
      >
        {busy === pendingAction.resourceId ? 'Unlinking…' : 'Confirm OIDC identity unlink'}
      </Button>
    {/if}
    {#if identities?.linking_available}<Button busy={busy === 'link'} onclick={onLink} disabled={Boolean(busy)}>
        {busy === 'link' ? 'Redirecting…' : 'Link an OIDC identity'}
      </Button>{/if}
  {/if}
  <FieldError id={`${id}-oidc-error`} message={error} />
  <p class="section-help">Cannot remove your only sign-in method.</p>
</section>

<style>
  .oidc-panel {
    grid-column: 1 / -1;
  }

  .identity-list {
    margin: 0;
    padding: 0;
    list-style: none;
  }

  li {
    display: flex;
    min-width: 0;
    align-items: center;
    justify-content: space-between;
    gap: var(--space);
    padding: 0.75rem 0;
    border-top: 1px solid var(--border-hairline);
  }

  li > div {
    display: grid;
    min-width: 0;
    gap: 0.125rem;
  }

  small {
    overflow-wrap: anywhere;
    color: var(--foreground-muted);
  }

  @media (max-width: 40rem) {
    li {
      flex-direction: column;
      align-items: stretch;
    }
  }
</style>
