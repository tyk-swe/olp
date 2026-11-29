<script lang="ts">
  import type { Snippet } from 'svelte';
  import Dialog from '#lib/components/Dialog.svelte';

  let {
    title,
    description,
    size = 'normal',
    children,
    onClose = () => {}
  }: {
    title: string;
    description: string;
    size?: 'normal' | 'wide';
    children: Snippet<[close: () => void]>;
    onClose?: () => void;
  } = $props();
</script>

<Dialog
  {title}
  {description}
  {size}
  dismissOnBackdrop={false}
  {onClose}
  {children}
/>
