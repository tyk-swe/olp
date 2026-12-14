<script lang="ts" generics="T">
  import Button from '#lib/components/Button.svelte';
  import ConfirmDialog from '#lib/components/ConfirmDialog.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import { useMutation } from '#lib/editing/action.svelte.js';
  let {
    label,
    description,
    identity,
    run,
    done = () => {},
    disabled = false,
    danger = false,
    requireConfirmation = true,
    small = false,
    refreshOnConflict,
    action = useMutation(async () => refreshOnConflict?.())
  }: {
    label: string;
    description: string;
    identity: string;
    run: (requestId: string) => Promise<T>;
    done?: (result: T) => void | Promise<void>;
    disabled?: boolean;
    requireConfirmation?: boolean;
    danger?: boolean;
    small?: boolean;
    refreshOnConflict?: () => Promise<unknown>;
    action?: ReturnType<typeof useMutation>;
  } = $props();
  let confirming = $state(false);
  function settle(confirmed: boolean) {
    if (requireConfirmation && !confirming) return;
    if (!confirmed) {
      action.reset();
      return;
    }
    void action.submit(
      identity,
      (_, requestId) => run(requestId),
      async (result) => {
        await done(result);
      }
    );
  }
</script>

<Button
  variant={danger ? 'danger' : 'secondary'}
  {small}
  {disabled}
  busy={action.busy}
  onclick={() => {
    if (requireConfirmation) confirming = true;
    else settle(true);
  }}
>
  {label}
</Button>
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
<FormErrorSummary message={action.error} />
