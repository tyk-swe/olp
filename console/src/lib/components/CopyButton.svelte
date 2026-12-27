<script lang="ts">
  import { onDestroy } from 'svelte';
  import type { ClassValue } from 'svelte/elements';
  import NavIcon from '#lib/components/NavIcon.svelte';

  type CopyButtonBaseProps = {
    value: string;
    label?: string;
    copiedLabel?: string;
    context?: string;
    disabled?: boolean;
    autofocus?: boolean;
    class?: ClassValue;
  };

  type CopyButtonProps =
    | (CopyButtonBaseProps & { iconOnly?: false; ariaLabel?: never })
    | (CopyButtonBaseProps & { iconOnly: true; ariaLabel?: string });

  let {
    value,
    label = 'Copy',
    copiedLabel = 'Copied',
    context,
    ariaLabel,
    disabled = false,
    autofocus = false,
    iconOnly = false,
    class: className = 'button button-secondary button-sm'
  }: CopyButtonProps = $props();

  let outcome = $state<{ value: string; copied: boolean }>();
  let reset: ReturnType<typeof setTimeout> | undefined;
  const current = $derived(outcome?.value === value ? outcome : undefined);
  const trimmedContext = $derived(context?.trim() || undefined);
  const composedLabel = $derived(trimmedContext ? `${label} for ${trimmedContext}` : label);
  const iconAriaLabel = $derived(ariaLabel ?? composedLabel);

  async function copy() {
    if (disabled) return;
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
  {disabled}
  aria-label={iconOnly ? iconAriaLabel : undefined}
  title={iconOnly ? (current?.copied ? copiedLabel : iconAriaLabel) : undefined}
  data-autofocus={autofocus || undefined}
  onclick={copy}
>
  <NavIcon name={current?.copied ? 'check' : 'copy'} size={iconOnly ? 14 : 16} />
  {#if !iconOnly}{current?.copied ? copiedLabel : label}{#if trimmedContext}<span class="sr-only">
        {` for ${trimmedContext}`}
      </span>{/if}{/if}
</button>
<span class={current?.copied === false ? 'inline-status' : 'sr-only'} role="status">
  {#if current}{current.copied ? copiedLabel : 'Copy failed. Select the text and copy it.'}{/if}
</span>
