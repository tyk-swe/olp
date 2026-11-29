<script lang="ts">
  import AccountDrainControl from './AccountDrainControl.svelte';
  import AccountStatus from './AccountStatus.svelte';
  import ResourceCard from './ResourceCard.svelte';
  import { formatDate, stateTitle } from '#lib/format.js';
  import {
    adapterLabel,
    allowanceEvidenceLabel,
    allowanceWindowSummary,
    cooldownSummary,
    extraUsageLabel,
    showsExtraUsage,
    nextMonthlyReset,
    servingHealthLabel,
    tokenCount
  } from './presentation';
  import type { CodeAccount } from '#lib/features/code-mode/api.js';

  let {
    items,
    allowed,
    busy,
    onEdit
  }: {
    items: CodeAccount[];
    allowed: boolean;
    busy: boolean;
    onEdit: (account: CodeAccount) => void;
  } = $props();
</script>

<p class="section-help">
  Eligibility depends on the grant, serving cooldowns and observed allowance.
  Unknown health means nothing was observed, enrollment does not test inference,
  a rejected refresh lapses the grant until you enroll again, and a passed retry
  or reset time permits a new attempt without changing the reported allowance,
  which is separate from local budgets and usage.
</p>
{#each items as account (account.id)}
  {#snippet actions()}
    <button
      class="button button-secondary button-sm"
      type="button"
      disabled={busy}
      onclick={() => onEdit(account)}
    >
      Edit account
    </button>
    <AccountDrainControl {account} disabled={busy} />
  {/snippet}
  <ResourceCard title={account.name} actions={allowed ? actions : undefined}>
    <dl class="detail-list">
      <dt>Subscription</dt>
      <dd><span class="badge">{adapterLabel(account.adapter)}</span></dd>
      {#if showsExtraUsage(account.adapter)}
        <dt>Extra Usage</dt>
        <dd>{extraUsageLabel(account.extra_usage_enabled)}</dd>
      {/if}
      <dt>Ordering signal</dt>
      <dd>
        No qualified model-to-limit mapping. Legacy eligibility and weighted
        selection apply.
      </dd>
      <dt>Account / principal</dt>
      <dd>{account.id} / {account.principal}</dd>
      <dt>Maximum simultaneous generations</dt>
      <dd>{account.max_concurrency ?? 'Not set'}</dd>
      <AccountStatus {account} />
      <dt>Grant state</dt>
      <dd>
        {account.grant_state === 'lapsed'
          ? 'Grant lapsed, enroll again'
          : stateTitle(account.grant_state)}
      </dd>
      <dt>Serving health</dt>
      <dd>
        {servingHealthLabel(account.health)}
        {#if account.health_observed_at}
          · Observed {formatDate(account.health_observed_at)}
        {/if}
      </dd>
      <dt>Serving retry time</dt>
      <dd>
        {account.unavailable_until
          ? formatDate(account.unavailable_until)
          : 'No serving cooldown reported'}
        {#if account.cooldowns?.length}
          {#each account.cooldowns as cooldown (cooldown.class + ':' + (cooldown.model ?? ''))}
            <p>
              {cooldownSummary(cooldown)} · until {formatDate(
                cooldown.retry_at
              )}
            </p>
          {/each}
        {/if}
      </dd>
      {#if account.cycle_anchor}
        <dt>Subscription cycle</dt>
        <dd>
          Anchor {account.cycle_anchor} · Monthly reset {nextMonthlyReset(
            account.cycle_anchor,
            new Date()
          ) ?? 'Unknown'}
        </dd>
      {/if}
      <dt>Native models</dt>
      <dd>{account.models.join(', ')}</dd>
      <dt>Provider / credential</dt>
      <dd>{account.provider_id} / {account.credential_id}</dd>
      <dt>Provider-reported allowance</dt>
      <dd>
        {#if account.allowance}
          {#each [{ label: 'Tokens', value: account.allowance.remaining_tokens, observation: account.allowance.token_observation ?? account.allowance }, { label: 'Requests', value: account.allowance.remaining_requests, observation: account.allowance.request_observation ?? account.allowance }] as count (count.label)}
            <p>
              {count.label}: {tokenCount(count.value)}
              {#if count.value != null}
                · Observed {formatDate(count.observation.observed_at)}
                · Reset {count.observation.resets_at
                  ? formatDate(count.observation.resets_at)
                  : 'Unknown'}
              {/if}
            </p>
          {/each}
          {#if account.allowance.windows?.length}
            {#each account.allowance.windows as window (window.limit_id + ':' + window.window)}
              <p>
                {window.limit_id} / {window.window}: {allowanceWindowSummary(
                  window
                )}<br />
                Window: {window.window_minutes == null
                  ? 'Unknown'
                  : window.window_minutes + ' minutes'} · Reset {window.resets_at
                  ? formatDate(window.resets_at)
                  : 'Unknown'}<br />
                {allowanceEvidenceLabel(window.evidence)} · Observed {formatDate(
                  window.observed_at
                )}
              </p>
            {/each}
          {:else}Percent: {account.allowance.remaining_percent == null
              ? 'Unknown'
              : account.allowance.remaining_percent + '%'}<br />Observed {formatDate(
              account.allowance.observed_at
            )} · Reset {account.allowance.resets_at
              ? formatDate(account.allowance.resets_at)
              : 'Unknown'}{/if}
        {:else}Unknown, no provider observation{/if}
      </dd>
      {#if account.allowance?.credits}
        <dt>Provider-reported credits</dt>
        <dd>
          Has credits: {account.allowance.credits.has_credits ? 'Yes' : 'No'} · Unlimited:
          {account.allowance.credits.unlimited ? 'Yes' : 'No'} · Balance: {account
            .allowance.credits.balance ?? 'Unknown'}<br />
          Observed {formatDate(account.allowance.credits.observed_at)}. Credits
          do not override exhausted subscription windows.
        </dd>
      {/if}
    </dl>
  </ResourceCard>
{/each}
