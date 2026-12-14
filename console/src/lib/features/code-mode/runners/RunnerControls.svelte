<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { command, type Command, type Result, type Runner } from './api.js';
  import { approvalURL, type LoginField } from './drafts.js';
  import SignInForm from './SignInForm.svelte';
  import ActivationForm from './ActivationForm.svelte';
  import RunnerUsage from './RunnerUsage.svelte';

  let { runner, refresh, canActivate }: { runner: Runner; refresh: () => Promise<unknown>; canActivate: boolean } =
    $props();
  const action = useAction<LoginField>();
  let response = $state.raw<{ discovery: Runner['discovered_at']; result: Result }>();
  const result = $derived(response?.discovery === runner.discovered_at ? response?.result : undefined);
  const status = $derived(result?.status ?? runner.status);
  const pending = $derived(result?.step || result?.prompt ? result : undefined);
  const url = $derived(approvalURL(result?.url));

  async function send(body: Command) {
    if (action.busy) return false;
    response = undefined;
    const accepted = await action.run(
      () => command(runner.id, body),
      async (value, current) => {
        await refresh();
        if (!current()) return;
        response = { discovery: runner.discovered_at, result: value };
        if (!value.prompt && !value.message) notify(body.kind === 'cancel' ? 'Sign-in cancelled' : 'Runner updated');
      },
      { key: body.kind, serverFields: body.kind === 'start' ? { method: 'method' } : {} }
    );
    if (!accepted && action.error) void refresh();
    return accepted;
  }
</script>

{#if result?.message}<p role="status" class="instructions">{result.message}</p>{/if}
{#if url}
  <a href={url.href} target="_blank" rel="noopener noreferrer">
    {pending ? 'Approve sign-in' : 'Open provider'} at {url.host}
  </a>
{:else if result?.url}
  <Callout tone="warning">The provider link requires HTTPS or loopback HTTP.</Callout>
{/if}

{#if status && !runner.signed_in && runner.placement === 'managed' && !runner.profile_id}
  {#key pending?.step ?? runner.discovered_at}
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
      {#if status.renews}<Button disabled={action.busy} onclick={() => send({ kind: 'renew' })}>
          Renew sign-in
        </Button>{/if}
      {#if status.usage}<Button disabled={action.busy} onclick={() => send({ kind: 'usage' })}>Load usage</Button>{/if}
      {#if status.checkin}<Button disabled={action.busy} onclick={() => send({ kind: 'checkin' })}>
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
    <RunnerUsage {status} quota={status.quota} disabled={action.busy} {send} />
  {/if}
  {#if !runner.profile_id && canActivate}
    {#if status.models.length}
      {#key runner.discovered_at}
        <ActivationForm id={runner.id} {status} disabled={action.busy} />
      {/key}
    {:else}
      <p>
        Discovery returned no supported text models. Check the signed-in account’s model access and refresh discovery
        before activation.
      </p>
    {/if}
  {/if}
{/if}

<style>
  .instructions {
    white-space: pre-wrap;
  }
</style>
