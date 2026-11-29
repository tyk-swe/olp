<script lang="ts" generics="T">
  import ConfirmDialog from '#lib/components/ConfirmDialog.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import {
    useMutationIntent,
    usePrincipalLifetime
  } from '#lib/editing/mutationIntent.svelte.js';
  let {
    label,
    description,
    identity,
    run,
    done = () => {},
    disabled = false,
    danger = false,
    small = false,
    refreshOnConflict,
    action = useAction(async () => refreshOnConflict?.())
  }: {
    label: string;
    description: string;
    identity: string;
    run: (requestId: string) => Promise<T>;
    done?: (result: T) => void | Promise<void>;
    disabled?: boolean;
    danger?: boolean;
    small?: boolean;
    refreshOnConflict?: () => Promise<unknown>;
    action?: ReturnType<typeof useAction>;
  } = $props();
  let confirming = $state(false);
  const intent = useMutationIntent();
  usePrincipalLifetime(() => {
    confirming = false;
  });

  function settle(confirmed: boolean) {
    if (!confirming) return;
    if (!confirmed) {
      intent.reset();
      return;
    }
    void action.run(
      () => intent.submit(identity, (_, requestId) => run(requestId)),
      async (result) => {
        await done(result);
      }
    );
  }
</script>

<button
  class={[
    'button',
    danger ? 'button-danger' : 'button-secondary',
    small && 'button-sm'
  ]}
  type="button"
  disabled={disabled || action.busy}
  aria-busy={action.busy || undefined}
  onclick={() => {
    confirming = true;
  }}
>
  {label}
</button>
{#if confirming}
  <ConfirmDialog
    title={`${label}?`}
    body={description}
    confirmLabel={`Confirm ${label.toLowerCase()}`}
    {danger}
    disabled={disabled || action.busy}
    onSettle={settle}
    onClose={() => {
      confirming = false;
    }}
  />
{/if}
{#if action.error}<p class="inline-problem" role="alert">{action.error}</p>{/if}
