<script lang="ts">
  import { onMount } from 'svelte';
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { command, type Command, type Result, type Runner, type UsageAction } from './api.js';
  import { approvalURL, type LoginField } from './drafts.js';
  import SignInForm from './SignInForm.svelte';
  import ActivationForm from './ActivationForm.svelte';

  let {
    runner,
    refresh,
    canActivate,
    onActivated,
    busy = $bindable(false)
  }: {
    onActivated?: (id: string) => void;
    busy?: boolean;
    runner: Runner;
    refresh: () => Promise<unknown>;
    canActivate: boolean;
  } = $props();
  const capture = usePrincipalLifetime(() => {});
  const action = useMutation<LoginField>();
  let response = $state.raw<{ discovery: Runner['discovered_at']; result: Result }>();
  const result = $derived(response?.discovery === runner.discovered_at ? response?.result : undefined);
  const status = $derived(result?.status ?? runner.status);
  const pending = $derived(result?.step || result?.prompt ? result : undefined);
  const url = $derived(approvalURL(result?.url));

  let activating = $state(false);
  $effect(() => {
    busy = action.busy || activating;
  });
  onMount(() => {
    if (onActivated && runner.signed_in && !runner.profile_id && !runner.status?.models.length)
      void send({ kind: 'refresh' });
  });

  async function send(body: Command) {
    if (action.busy) return false;
    response = undefined;
    const accepted = await action.submit(
      body,
      (input, requestId) => command(runner.id, input, requestId),
      async (value, current) => {
        await refresh();
        if (!current()) return;
        response = { discovery: runner.discovered_at, result: value };
        if (!value.prompt && !value.message) notify(body.kind === 'cancel' ? 'Sign-in cancelled' : 'Runner updated');
      },
      {
        key: body.kind === 'action' ? `action:${body.action_id}` : body.kind,
        serverFields: body.kind === 'start' ? { method: 'method' } : { answer: 'answer' }
      }
    );
    if (!accepted && action.error) void refresh();
    return accepted;
  }

  async function runUsageAction(item: UsageAction) {
    const current = capture();
    const confirmed = await confirmAction({
      title: item.label,
      body: item.confirm || 'Run this action on the provider account?',
      confirmLabel: item.label
    });
    if (confirmed && current() && !action.busy && status?.actions && status.quota?.actions?.includes(item))
      await send({ kind: 'action', action_id: item.id });
  }
</script>

{#if result?.message}<p role="status" class="pre-wrap">{result.message}</p>{/if}
{#if url}
  <a href={url.href} target="_blank" rel="noopener noreferrer">
    {pending ? 'Approve sign-in' : 'Open provider'} at {url.host}
  </a>
{:else if result?.url}
  <Callout tone="warning">The provider link requires HTTPS or loopback HTTP.</Callout>
{/if}

{#if status && !runner.signed_in && runner.placement === 'managed' && !runner.profile_id}
  {#key pending?.step}
    <SignInForm {status} {pending} {action} {send} />
  {/key}
{:else}
  <FormErrorSummary message={action.error} />
  {#if !runner.signed_in && runner.profile_id}<p>Pair a new runner to sign in with a new account.</p>{/if}
{/if}

{#if !pending}
  <div class="page-actions">
    <Button disabled={action.busy} busy={action.key === 'refresh'} onclick={() => send({ kind: 'refresh' })}>
      Refresh discovery
    </Button>
    {#if status && runner.signed_in}
      {#if status.renews}<Button
          disabled={action.busy}
          busy={action.key === 'renew'}
          onclick={() => send({ kind: 'renew' })}
        >
          Renew sign-in
        </Button>{/if}
      {#if status.usage}<Button
          disabled={action.busy}
          busy={action.key === 'usage'}
          onclick={() => send({ kind: 'usage' })}
        >
          Load usage
        </Button>{/if}
      {#if status.checkin}<Button
          disabled={action.busy}
          busy={action.key === 'checkin'}
          onclick={() => send({ kind: 'checkin' })}
        >
          Check in
        </Button>{/if}
    {/if}
  </div>
{/if}

{#if status?.fallback}
  <Callout tone="warning">
    The provider returned default models. Refresh discovery to check current availability.
  </Callout>
{/if}
{#if runner.signed_in && status?.signed_in}
  {#if status.quota}
    {@const quota = status.quota}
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
            <Button
              disabled={action.busy}
              busy={action.key === `action:${item.id}`}
              onclick={() => runUsageAction(item)}
            >
              {item.label}
            </Button>
          {/each}
        </div>
      {/if}
    </section>
  {/if}
  {#if !runner.profile_id && canActivate}
    {#if status.models.length}
      {#key runner.discovered_at}
        <ActivationForm id={runner.id} {status} disabled={action.busy} {onActivated} bind:busy={activating} />
      {/key}
    {:else}
      <p>
        Discovery returned no supported text models. Check the signed-in account’s model access and refresh discovery
        before activation.
      </p>
    {/if}
  {/if}
{/if}
