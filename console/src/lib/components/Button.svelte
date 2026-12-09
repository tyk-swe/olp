<script lang="ts">
  import type { HTMLButtonAttributes } from 'svelte/elements';

  type Props = HTMLButtonAttributes & {
    variant?: 'primary' | 'secondary' | 'danger' | 'quiet';
    small?: boolean;
    icon?: boolean;
    busy?: boolean;
  };

  let {
    variant = 'secondary',
    small = false,
    icon = false,
    busy = false,
    type = 'button',
    disabled,
    class: className,
    children,
    ...rest
  }: Props = $props();
</script>

<button
  {type}
  class={['button', `button-${variant}`, small && 'button-sm', icon && 'button-icon', className]}
  disabled={disabled || busy}
  aria-busy={busy || undefined}
  {...rest}
>
  {@render children?.()}
</button>
