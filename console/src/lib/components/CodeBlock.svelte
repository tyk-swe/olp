<script lang="ts">
  import type { Snippet } from 'svelte';

  let {
    label,
    code,
    maxHeight,
    class: className = '',
    children,
    ...rest
  }: {
    label: string;
    code?: string;
    maxHeight?: string;
    class?: string;
    children?: Snippet;
    'data-testid'?: string;
  } = $props();
</script>

<!-- svelte-ignore a11y_no_noninteractive_tabindex (Keyboard focus enables scrolling overflowed code and log content.) -->
<pre
  class={className ? `code-block ${className}` : 'code-block'}
  role="region"
  aria-label={label}
  tabindex="0"
  style:max-height={maxHeight}
  {...rest}>{#if children}{@render children()}{:else if code !== undefined}<code>{code}</code>{/if}</pre>
