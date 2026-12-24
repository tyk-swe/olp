<script lang="ts">
  import type { HTMLButtonAttributes } from 'svelte/elements';

  type Props = Omit<HTMLButtonAttributes, 'type' | 'role' | 'aria-checked'> & {
    checked: boolean;
    onChange?: (checked: boolean) => void;
  };

  let { checked, disabled = false, class: className, onclick, onChange, ...rest }: Props = $props();

  function handleClick(event: MouseEvent & { currentTarget: EventTarget & HTMLButtonElement }) {
    if (disabled) return;
    onChange?.(!checked);
    onclick?.(event);
  }
</script>

<button
  {...rest}
  type="button"
  role="switch"
  class={['switch-track', { checked }, className]}
  aria-checked={checked}
  {disabled}
  onclick={handleClick}
>
  <span class="switch-knob" aria-hidden="true"></span>
</button>

<style>
  .switch-track {
    position: relative;
    display: inline-flex;
    flex-shrink: 0;
    width: 2.25rem;
    height: 1.25rem;
    padding: 0.125rem;
    border: 0;
    border-radius: var(--radius-pill);
    background: var(--border);
    cursor: pointer;
    transition: background-color var(--duration-press) var(--ease-out);
  }

  .switch-track.checked {
    background: var(--foreground);
  }

  .switch-track:disabled {
    opacity: 0.5;
    cursor: not-allowed;
  }

  .switch-knob {
    width: 1rem;
    height: 1rem;
    border-radius: var(--radius-pill);
    background: var(--surface);
    transform: translateX(0);
    transition: transform var(--duration-press) var(--ease-out);
  }

  .switch-track.checked .switch-knob {
    transform: translateX(1rem);
  }

  @media (prefers-reduced-motion: reduce) {
    .switch-track,
    .switch-knob {
      transition: none;
    }
  }

  @media (forced-colors: active) {
    .switch-track {
      border: 1px solid ButtonText;
    }

    .switch-track.checked {
      background: Highlight;
    }

    .switch-knob {
      background: ButtonText;
    }
  }
</style>
