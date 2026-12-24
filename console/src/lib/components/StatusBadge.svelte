<script lang="ts">
  import type { Snippet } from 'svelte';

  export type StatusTone = 'neutral' | 'accent' | 'success' | 'warning' | 'danger';

  let {
    label,
    tone = 'neutral',
    title,
    class: className,
    children
  }: { label?: string; tone?: StatusTone | ''; title?: string; class?: string; children?: Snippet } = $props();
</script>

<span class={['badge', tone && tone !== 'neutral' && tone, className]} {title}>
  {#if children}{@render children()}{:else}{label}{/if}
</span>
