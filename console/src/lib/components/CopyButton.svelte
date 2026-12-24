<script lang="ts">
  import { onDestroy } from 'svelte';
  import type { ClassValue } from 'svelte/elements';
  import NavIcon from '#lib/components/NavIcon.svelte';

  let {
    value,
    label = 'Copy',
    copiedLabel = 'Copied',
    ariaLabel,
    autofocus = false,
    iconOnly = false,
    class: className = 'button button-secondary button-sm'
  }: {
    value: string;
    label?: string;
    copiedLabel?: string;
    ariaLabel?: string;
    autofocus?: boolean;
    iconOnly?: boolean;
    class?: ClassValue;
  } = $props();

  let outcome = $state<{ value: string; copied: boolean }>();
  let reset: ReturnType<typeof setTimeout> | undefined;
  const current = $derived(outcome?.value === value ? outcome : undefined);

  async function copy() {
    const copying = value;
    let copied: boolean;
    try {
      await navigator.clipboard.writeText(copying);
      copied = true;
    } catch {
      copied = false;
    }
    clearTimeout(reset);
    outcome = { value: copying, copied };
    if (copied) reset = setTimeout(() => (outcome = undefined), 2000);
  }

  onDestroy(() => clearTimeout(reset));
</script>

<button
  class={className}
  type="button"
  aria-label={ariaLabel ?? (iconOnly ? label : undefined)}
  title={iconOnly ? (current?.copied ? copiedLabel : (ariaLabel ?? label)) : undefined}
  data-autofocus={autofocus || undefined}
  onclick={copy}
>
  <NavIcon name={current?.copied ? 'check' : 'copy'} size={iconOnly ? 14 : 16} />
  {#if !iconOnly}{current?.copied ? copiedLabel : label}{/if}
</button>
<span class={current?.copied === false ? 'inline-status' : 'sr-only'} role="status">
  {#if current}{current.copied ? copiedLabel : 'Copy failed. Select the text and copy it.'}{/if}
</span>
