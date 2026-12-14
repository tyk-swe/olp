<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import type { Command, Result, UsageAction } from './api.js';

  let {
    status,
    quota,
    disabled,
    send
  }: {
    status: Result['status'];
    quota: NonNullable<Result['status']['quota']>;
    disabled: boolean;
    send: (body: Command) => Promise<boolean>;
  } = $props();
  const capture = usePrincipalLifetime(() => {});

  async function run(item: UsageAction) {
    const current = capture();
    const confirmed = await confirmAction({
      title: item.label,
      body: item.confirm || 'Run this action on the provider account?',
      confirmLabel: item.label
    });
    if (confirmed && current() && !disabled && status.actions && quota.actions?.includes(item))
      await send({ kind: 'action', action_id: item.id });
  }
</script>

<section class="stack">
  <h3>Usage</h3>
  {#if quota.notRead}<p>Usage unavailable. Load usage to try again.</p>{/if}
  <dl class="detail-list">
    {#if quota.plan}<dt>Plan</dt>
      <dd>{quota.plan}</dd>{/if}
    {#if quota.balance}<dt>Balance</dt>
      <dd>{quota.balance}</dd>{/if}
    {#if quota.until}<dt>Until</dt>
      <dd>{quota.until}</dd>{/if}
    {#if quota.renew}<dt>Renewal</dt>
      <dd>{quota.renew}</dd>{/if}
    {#if quota.signIn}<dt>Sign-in</dt>
      <dd>{quota.signIn}</dd>{/if}
    {#each quota.windows as window, index (index)}
      <dt>{window.name || 'Window'}</dt>
      <dd>
        {window.display ||
          (window.limit
            ? `${window.amount} of ${window.limit} ${window.unit}`
            : window.used === null
              ? 'Unavailable'
              : `${window.used} used`)}
        {#if window.resetsAt}
          · Resets {window.resetsAt}{:else if window.resetSecs > 0}
          · Resets in {window.resetSecs}s{/if}
      </dd>
    {/each}
  </dl>
  {#if status.actions && quota.actions?.length}
    <div class="page-actions">
      {#each quota.actions as item (item.id)}
        <Button {disabled} onclick={() => run(item)}>{item.label}</Button>
      {/each}
    </div>
  {/if}
</section>
