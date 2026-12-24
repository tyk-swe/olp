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
    align-items: center;
    width: 2.5rem;
    height: var(--target-min);
    padding: 0.1875rem;
    border: 1px solid var(--border-field);
    border-radius: var(--radius-pill);
    background: var(--surface-subtle);
    cursor: pointer;
    transition: background-color var(--duration-press) var(--ease-out);
  }

  .switch-track.checked {
    border-color: var(--foreground);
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
    background: var(--foreground-muted);
    transform: translateX(0);
    transition: transform var(--duration-press) var(--ease-out);
  }

  .switch-track.checked .switch-knob {
    background: var(--surface);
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
      border-color: Highlight;
      background: Highlight;
    }

    .switch-knob {
      background: ButtonText;
    }

    .switch-track.checked .switch-knob {
      background: HighlightText;
    }
  }
</style>
