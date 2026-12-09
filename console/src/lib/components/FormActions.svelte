<script lang="ts">
  import type { Snippet } from 'svelte';
  import Button from './Button.svelte';

  let {
    submit,
    busyLabel,
    busy = false,
    disabled = false,
    onCancel,
    cancelLabel = 'Cancel',
    sticky = false,
    children
  }: {
    submit?: string;
    busyLabel?: string;
    busy?: boolean;
    disabled?: boolean;
    onCancel?: () => void;
    cancelLabel?: string;
    sticky?: boolean;
    children?: Snippet;
  } = $props();
</script>

<div class="form-actions" class:is-sticky={sticky}>
  {#if submit}<Button type="submit" variant="primary" {busy} {disabled}>
      {busy && busyLabel ? busyLabel : submit}
    </Button>{/if}
  {#if onCancel}<Button disabled={busy} onclick={onCancel}>{cancelLabel}</Button>{/if}
  {@render children?.()}
</div>
