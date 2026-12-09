<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Dialog from '#lib/components/Dialog.svelte';

  let {
    title,
    body,
    confirmLabel,
    danger = false,
    disabled = false,
    onSettle,
    onClose = () => {}
  }: {
    title: string;
    body: string;
    confirmLabel: string;
    danger?: boolean;
    disabled?: boolean;
    onSettle: (confirmed: boolean) => void;
    onClose?: () => void;
  } = $props();

  let confirmed = false;
</script>

<Dialog
  {title}
  description={body}
  onClose={() => {
    if (!confirmed) onSettle(false);
    onClose();
  }}
>
  {#snippet children(close)}
    <div class="choices">
      <Button data-autofocus onclick={close}>Cancel</Button>
      <Button
        variant={danger ? 'danger' : 'primary'}
        {disabled}
        onclick={() => {
          confirmed = true;
          onSettle(true);
          close();
        }}
      >
        {confirmLabel}
      </Button>
    </div>
  {/snippet}
</Dialog>

<style>
  .choices {
    display: flex;
    flex-wrap: wrap;
    justify-content: flex-end;
    gap: 0.5rem;
    margin-top: 0.5rem;
  }
</style>
