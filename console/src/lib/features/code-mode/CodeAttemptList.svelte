<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { formatDate, stateLabel, stateTitle } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import type {
    CodeAccount,
    CodeAttempt,
    CodeDecision
  } from '#lib/features/code-mode/api.js';
  import { shortId, type CodeDirectory } from './inventory';
  import {
    allowanceChargeSummary,
    decisionReasonLabel,
    recoveryReasonLabel,
    refusalAdvice,
    reservationLabel,
    servingHealthLabel,
    skipClassLabel,
    tokenCount,
    usageCertaintyLabel
  } from './presentation';
  import ResourceCard from './ResourceCard.svelte';

  let {
    items,
    accounts,
    directory,
    accountsPending,
    decisionByAttempt,
    decisionsPending,
    decisionsError,
    stale,
    onShowSource,
    onShowConversation
  }: {
    items: CodeAttempt[];
    accounts: CodeAccount[];
    directory?: CodeDirectory;
    accountsPending: boolean;
    decisionByAttempt: ReadonlyMap<CodeDecision['attempt_id'], CodeDecision>;
    decisionsPending: boolean;
    decisionsError: Error | null;
    stale: boolean;
    onShowSource: (attemptId: string) => void;
    onShowConversation: (bindingId: string) => void;
  } = $props();

  function accountName(id: string | null | undefined): string {
    if (!id) return 'None';
    return (
      directory?.accounts.get(id)?.name ??
      accounts.find((account) => account.id === id)?.name ??
      id
    );
  }
</script>

{#each items as attempt (attempt.id)}
  {@const currentAccount = accounts.find(
    (account) => account.id === attempt.account_id
  )}
  {@const route = directory?.routes.get(attempt.route_id)}
  {@const keyName = directory?.keys.get(attempt.api_key_id)}
  {@const decision = decisionByAttempt.get(attempt.id)}
  {#snippet actions()}
    {#if attempt.paid_binding_id ?? attempt.binding_id}
      <button
        type="button"
        class="button button-secondary button-sm"
        disabled={stale}
        onclick={() =>
          onShowConversation((attempt.paid_binding_id ?? attempt.binding_id)!)}
      >
        Conversation attempts
      </button>
    {/if}
  {/snippet}
  <ResourceCard title={`${attempt.operation} · ${attempt.model}`} {actions}>
    <div class="badges">
      <StatusBadge
        label={stateLabel(attempt.state)}
        tone={attempt.state === 'settled'
          ? 'success'
          : attempt.state === 'uncertain' || attempt.state === 'bound_violation'
            ? 'warning'
            : 'neutral'}
      />
      {#if attempt.upstream_status != null}
        <span class="badge">HTTP {attempt.upstream_status}</span>
      {/if}
      {#if attempt.codex_cli_identity_enabled}
        <StatusBadge label="Codex identity policy" tone="warning" />
      {/if}
    </div>

    <dl class="detail-list">
      <dt>Route & key</dt>
      <dd>
        {route ? `/code/${route.slug}` : shortId(attempt.route_id)} · {keyName ??
          shortId(attempt.api_key_id)}
      </dd>
      <dt>Target</dt>
      <dd>
        {attempt.paid_provider_id
          ? `Paid API (${shortId(attempt.paid_provider_id)} / ${shortId(attempt.paid_slot_id ?? '')})`
          : accountName(attempt.account_id)}
      </dd>
      {#if attempt.requested_model && attempt.requested_model !== attempt.model}
        <dt>Requested -> Selected</dt>
        <dd>{attempt.requested_model} -> {attempt.model}</dd>
      {/if}
      <dt>Account decision</dt>
      <dd>
        {#if attempt.paid_provider_id}
          Paid target
        {:else if decision}
          {decisionReasonLabel(decision.reason)} · {accountName(
            decision.chosen_account_id
          )}
          {#if decision.recovery_envelope}
            · recovery {decision.recovery_envelope} #{decision.recovery_ordinal}
          {/if}
          {#if decision.skipped.length}
            <p class="muted">
              Skipped: {decision.skipped
                .map(
                  (skipped) =>
                    `${accountName(skipped.account_id)} (${skipClassLabel(skipped.class)})`
                )
                .join(', ')}
            </p>
          {/if}
        {:else if decisionsError}
          <span role="alert">
            Could not load account decision. {errorMessage(decisionsError)}
          </span>
        {:else}
          {decisionsPending
            ? 'Loading account decision…'
            : 'No decision recorded for this attempt'}
        {/if}
      </dd>
      <dt>Tokens</dt>
      <dd>
        Measured: {tokenCount(attempt.reported_tokens)} ({usageCertaintyLabel(
          attempt
        )}) · {reservationLabel(attempt)}: {tokenCount(attempt.reserved_tokens)}
      </dd>
      <dt>Started / finished</dt>
      <dd>
        {formatDate(attempt.created_at)} / {attempt.finished_at
          ? formatDate(attempt.finished_at)
          : 'In progress'}
      </dd>
      {#if attempt.refusal}
        <dt>Refusal</dt>
        <dd>
          <code>{attempt.refusal}</code>
          <p class="section-help">{refusalAdvice(attempt.refusal)}</p>
        </dd>
      {/if}
    </dl>

    {#if attempt.state === 'uncertain'}
      <p class="section-help">
        Consumption is uncertain. The reservation stays charged durably and OLP
        will not replay this request.
      </p>
    {/if}

    <Advanced label="Technical details">
      <dl class="detail-list">
        <dt>Attempt ID</dt>
        <dd><code>{attempt.id}</code></dd>
        <dt>Binding ID</dt>
        <dd><code>{attempt.paid_binding_id ?? attempt.binding_id}</code></dd>
        <dt>Outcome</dt>
        <dd>
          {attempt.outcome_origin ?? 'Not observed'} / {attempt.outcome ??
            'Not observed'}
          {#if attempt.outcome_observed_at}
            · {formatDate(attempt.outcome_observed_at)}
          {/if}
        </dd>
        <dt>Token breakdown</dt>
        <dd>
          Input {tokenCount(attempt.input_tokens)} · Output {tokenCount(
            attempt.output_tokens
          )} · Cached {tokenCount(attempt.cached_tokens)} · Reasoning {tokenCount(
            attempt.reasoning_tokens
          )}
        </dd>
        {#if attempt.allowance_charge}
          <dt>Observed charge</dt>
          <dd>{allowanceChargeSummary(attempt)}</dd>
        {/if}
        {#if attempt.paid_binding_id}
          <dt>Paid accounting</dt>
          <dd>{stateTitle(attempt.paid_monetary_state ?? undefined)}</dd>
        {/if}
        <dt>Recovery</dt>
        <dd>
          {attempt.nonexecution
            ? 'Proven not executed'
            : 'Nonexecution not proven'}
          {#if attempt.recovery_from}
            · {recoveryReasonLabel(attempt)} from
            <button
              type="button"
              class="text-button"
              disabled={stale}
              onclick={() => onShowSource(attempt.recovery_from!)}
            >
              {shortId(attempt.recovery_from)}
            </button>
          {/if}
        </dd>
        {#if !attempt.paid_provider_id}
          <dt>Current account state</dt>
          <dd>
            {#if currentAccount}
              {currentAccount.eligible ? 'Eligible' : 'Ineligible'} · {servingHealthLabel(
                currentAccount.health
              )} · grant {stateLabel(currentAccount.grant_state)}
            {:else}
              {accountsPending ? 'Loading…' : 'Unknown'}
            {/if}
          </dd>
        {/if}
      </dl>
    </Advanced>
  </ResourceCard>
{/each}

<style>
  .badges {
    display: flex;
    flex-wrap: wrap;
    gap: 0.35rem;
    margin-bottom: 0.5rem;
  }

  .muted {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
</style>
