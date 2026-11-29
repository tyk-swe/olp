<script lang="ts">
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
      <button
        class="button button-secondary"
        type="button"
        data-autofocus
        onclick={close}
      >
        Cancel
      </button>
      <button
        class="button"
        class:button-primary={!danger}
        class:button-danger={danger}
        type="button"
        {disabled}
        onclick={() => {
          confirmed = true;
          onSettle(true);
          close();
        }}
      >
        {confirmLabel}
      </button>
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
