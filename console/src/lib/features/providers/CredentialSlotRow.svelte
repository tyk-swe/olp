<script lang="ts">
  import type { Snippet } from 'svelte';
  import type {
    CredentialSlot,
    CredentialSlotPool
  } from '#lib/domain/providers/api.js';

  let {
    slot,
    health,
    grant,
    canManage,
    busy,
    enrolling,
    onEdit,
    onEnroll,
    onValidate,
    removal
  }: {
    slot: CredentialSlot;
    health: NonNullable<CredentialSlotPool['health']>[string] | undefined;
    grant: boolean;
    canManage: boolean;
    busy: string;
    enrolling: boolean;
    onEdit: () => void;
    onEnroll: () => void;
    onValidate: () => void;
    removal: Snippet;
  } = $props();

  const lapsed = $derived(Boolean(health?.lapsed));
</script>

<li>
  <div class="facts">
    <strong>{slot.name}</strong><span>
      {slot.enabled ? 'Enabled' : 'Disabled'} · Priority {slot.priority} · Weight
      {slot.weight}
    </span>{#if health}<small>
        <span class:revoked={health.revoked || lapsed}>
          {health.revoked
            ? grant
              ? 'Revoked, re-enroll its grant'
              : 'Revoked, stage a replacement secret'
            : lapsed
              ? 'Grant lapsed, re-enroll it'
              : health.active_credential_version_id ===
                    slot.credential_version_id && slot.credential_version_id
                ? 'Active'
                : health.active_credential_version_id
                  ? 'Change staged'
                  : 'Draft'}
        </span>
        · {health.cooling_down
          ? 'Cooling down'
          : health.cooling_down === false
            ? 'Available'
            : 'Live health unknown'} · {health.validated_at
          ? 'Access validated'
          : 'Access validation required'}
      </small>{#if health.usage}<small>
          {health.usage.requests_this_minute} / {slot.requests_per_minute ??
            'unlimited'} requests this minute · {health.usage
            .tokens_this_minute} / {slot.tokens_per_minute ?? 'unlimited'} tokens{#if slot.input_tokens_per_minute != null}
            · {health.usage.input_tokens_this_minute} / {slot.input_tokens_per_minute}
            input tokens{/if}{#if slot.output_tokens_per_minute != null}
            · {health.usage.output_tokens_this_minute} / {slot.output_tokens_per_minute}
            output tokens{/if}
          · {health.usage.concurrent_requests} / {slot.max_concurrency ??
            'unlimited'} concurrent
        </small>{/if}{/if}<small>
      {slot.allowed_models?.length || 'All'} models · {slot.allowed_routes
        ?.length || 'All'} routes
    </small>
  </div>
  <div class="form-actions">
    {#if canManage}<button
        class="button button-secondary button-sm"
        type="button"
        disabled={Boolean(busy)}
        onclick={onEdit}
      >
        {grant ? 'Edit' : 'Edit / rotate'}
      </button>{#if grant}<button
          class={[
            'button button-sm',
            lapsed ? 'button-primary' : 'button-secondary'
          ]}
          type="button"
          aria-busy={busy === `enroll-${slot.id}`}
          disabled={Boolean(busy) || enrolling}
          onclick={onEnroll}
        >
          {busy === `enroll-${slot.id}`
            ? 'Starting sign-in…'
            : slot.credential_version_id
              ? 'Re-enroll grant'
              : 'Enroll grant'}
        </button>{/if}<button
        class="button button-secondary button-sm"
        type="button"
        aria-busy={busy === slot.id}
        disabled={Boolean(busy) || !slot.credential_version_id}
        onclick={onValidate}
      >
        {busy === slot.id ? 'Validating…' : 'Validate access'}
      </button>{/if}
    {@render removal()}
  </div>
</li>

<style>
  li {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-tight) var(--space);
    padding-block: 0.875rem;
    border-top: 1px solid var(--border-hairline);
  }

  .facts {
    display: grid;
    min-width: min(100%, 12rem);
    flex: 1 1 18rem;
    gap: 0.125rem;
  }

  span,
  small {
    color: var(--foreground-muted);
  }

  .revoked {
    color: var(--warning);
  }
</style>
