<script lang="ts">
  import CopyButton from '#lib/components/CopyButton.svelte';
  import Dialog from '#lib/components/Dialog.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { formatDate, stateTitle } from '#lib/format.js';
  import type { CodeAccount } from '#lib/features/code-mode/api.js';
  import AccountStatus from './AccountStatus.svelte';
  import type { CodeDirectory } from './inventory';
  import {
    accountStatusBadge,
    adapterLabel,
    allowanceEvidenceLabel,
    allowanceWindowSummary,
    cooldownSummary,
    extraUsageLabel,
    hasActiveUnavailability,
    nextMonthlyReset,
    servingHealthLabel,
    showsExtraUsage,
    tokenCount
  } from './presentation';

  let {
    account,
    directory,
    onClose
  }: {
    account: CodeAccount;
    directory: CodeDirectory;
    onClose: () => void;
  } = $props();

  const status = $derived(accountStatusBadge(account));
  const activeUnavailable = $derived(
    hasActiveUnavailability(account.unavailable_until)
  );
  const activeCooldowns = $derived(
    (account.cooldowns ?? []).filter((cooldown) =>
      hasActiveUnavailability(cooldown.retry_at)
    )
  );
  const providerName = $derived(directory.providers.get(account.provider_id));
</script>

<Dialog
  title={account.name}
  description={`${adapterLabel(account.adapter)} subscription account`}
  placement="side"
  {onClose}
>
  <div class="details">
    <div class="header-badges">
      <StatusBadge label={status.label} tone={status.tone} />
      <span class="badge">{adapterLabel(account.adapter)}</span>
    </div>

    <dl class="detail-list">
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
      <dt>Cooldowns</dt>
      <dd>
        {#if activeUnavailable && account.unavailable_until}
          Retry after {formatDate(account.unavailable_until)}
        {:else if !activeCooldowns.length}
          None active
        {/if}
        {#if activeCooldowns.length}
          {#each activeCooldowns as cooldown (cooldown.class + ':' + (cooldown.model ?? ''))}
            <p>
              {cooldownSummary(cooldown)} · until {formatDate(
                cooldown.retry_at
              )}
            </p>
          {/each}
        {/if}
      </dd>
      <dt>Native models</dt>
      <dd>{account.models.join(', ')}</dd>
      <dt>Max simultaneous generations</dt>
      <dd>{account.max_concurrency ?? 'No limit'}</dd>
      {#if showsExtraUsage(account.adapter)}
        <dt>Extra Usage</dt>
        <dd>{extraUsageLabel(account.extra_usage_enabled)}</dd>
      {/if}
      {#if account.cycle_anchor}
        <dt>Subscription cycle</dt>
        <dd>
          Anchor {account.cycle_anchor} · Next monthly reset {nextMonthlyReset(
            account.cycle_anchor,
            new Date()
          ) ?? 'Unknown'}
        </dd>
      {/if}
      <dt>Provider-reported allowance</dt>
      <dd>
        {#if account.allowance}
          {#each [{ label: 'Tokens', value: account.allowance.remaining_tokens, observation: account.allowance.token_observation ?? account.allowance }, { label: 'Requests', value: account.allowance.remaining_requests, observation: account.allowance.request_observation ?? account.allowance }] as count (count.label)}
            {#if count.value != null}
              <p>
                {count.label}: {tokenCount(count.value)} · Observed {formatDate(
                  count.observation.observed_at
                )}
                {#if count.observation.resets_at}
                  · Resets {formatDate(count.observation.resets_at)}
                {/if}
              </p>
            {/if}
          {/each}
          {#if account.allowance.windows?.length}
            {#each account.allowance.windows as window (window.limit_id + ':' + window.window)}
              <p>
                {window.limit_id} / {window.window}: {allowanceWindowSummary(
                  window
                )}
                <br />
                {allowanceEvidenceLabel(window.evidence)} · Observed {formatDate(
                  window.observed_at
                )}
                {#if window.resets_at}
                  · Resets {formatDate(window.resets_at)}
                {/if}
              </p>
            {/each}
          {:else if account.allowance.remaining_percent != null}
            <p>
              {account.allowance.remaining_percent}% remaining · Observed {formatDate(
                account.allowance.observed_at
              )}
              {#if account.allowance.resets_at}
                · Resets {formatDate(account.allowance.resets_at)}
              {/if}
            </p>
          {/if}
        {:else}
          No provider observation yet
        {/if}
      </dd>
      {#if account.allowance?.credits}
        <dt>Provider-reported credits</dt>
        <dd>
          Has credits: {account.allowance.credits.has_credits ? 'Yes' : 'No'} · Unlimited:
          {account.allowance.credits.unlimited ? 'Yes' : 'No'} · Balance: {account
            .allowance.credits.balance ?? 'Unknown'}
        </dd>
      {/if}
      <dt>Provider</dt>
      <dd>{providerName ?? account.provider_id}</dd>
      <dt>Principal</dt>
      <dd><code>{account.principal}</code></dd>
      <dt>Account ID</dt>
      <dd class="id-row">
        <code>{account.id}</code>
        <CopyButton value={account.id} ariaLabel="Copy account ID" />
      </dd>
      <dt>Credential ID</dt>
      <dd class="id-row">
        <code>{account.credential_id}</code>
        <CopyButton
          value={account.credential_id}
          ariaLabel="Copy credential ID"
        />
      </dd>
    </dl>

    <p class="section-help">
      Account selection uses pool weights and cooldowns. Provider-reported
      allowance is informational and separate from local token budgets.
    </p>
  </div>
</Dialog>

<style>
  .details {
    display: grid;
    gap: 1rem;
  }

  .header-badges {
    display: flex;
    flex-wrap: wrap;
    gap: 0.4rem;
  }

  .id-row {
    display: inline-flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.35rem;
  }

  code {
    overflow-wrap: anywhere;
  }
</style>
