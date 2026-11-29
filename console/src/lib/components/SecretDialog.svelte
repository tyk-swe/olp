<script lang="ts">
  import type { Snippet } from 'svelte';
  import Dialog from '#lib/components/Dialog.svelte';

  let {
    eyebrow,
    title,
    description,
    size = 'normal',
    children,
    onClose = () => {}
  }: {
    eyebrow: string;
    title: string;
    description: string;
    size?: 'normal' | 'wide';
    children: Snippet<[close: () => void]>;
    onClose?: () => void;
  } = $props();
</script>

<Dialog
  {eyebrow}
  {title}
  {description}
  {size}
  dismissOnBackdrop={false}
  {onClose}
  {children}
/>
