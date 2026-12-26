<script lang="ts">
  import type { HTMLButtonAttributes } from 'svelte/elements';

  type Props = HTMLButtonAttributes & {
    variant?: 'primary' | 'secondary' | 'danger' | 'quiet';
    small?: boolean;
    icon?: boolean;
    busy?: boolean;
    /**
     * Visually-hidden context appended after the visible button label for assistive technologies.
     * Do not combine with `aria-label`, which overrides child text in the accessibility tree.
     */
    srContext?: string;
  };

  let {
    variant = 'secondary',
    small = false,
    icon = false,
    busy = false,
    srContext,
    type = 'button',
    disabled,
    'aria-disabled': ariaDisabled,
    onclick,
    onkeydown,
    class: className,
    children,
    ...rest
  }: Props = $props();

  function handleClick(event: MouseEvent & { currentTarget: EventTarget & HTMLButtonElement }) {
    if (busy) {
      event.preventDefault();
      event.stopImmediatePropagation();
      return;
    }
    onclick?.(event);
  }

  function handleKeydown(event: KeyboardEvent & { currentTarget: EventTarget & HTMLButtonElement }) {
    if (busy && (event.key === 'Enter' || event.key === ' ')) {
      event.preventDefault();
      event.stopImmediatePropagation();
      return;
    }
    onkeydown?.(event);
  }
</script>

<button
  {type}
  class={['button', `button-${variant}`, small && 'button-sm', icon && 'button-icon', className]}
  disabled={disabled || undefined}
  aria-disabled={busy ? 'true' : ariaDisabled}
  aria-busy={busy || undefined}
  onclick={handleClick}
  onkeydown={handleKeydown}
  {...rest}
>
  {@render children?.()}{#if srContext?.trim()}<span class="sr-only">{` ${srContext.trim()}`}</span>{/if}
</button>
