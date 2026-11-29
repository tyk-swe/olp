<script lang="ts">
  import NavIcon from '#lib/components/NavIcon.svelte';
  import { toasts } from '#lib/components/toasts.svelte.js';
</script>

<div class="toaster" aria-live="polite" role="status">
  {#each toasts.items as toast (toast.id)}
    <div
      class="toast {toast.tone}"
      role="group"
      onpointerenter={() => toasts.hold(toast.id, 'pointer')}
      onpointerleave={() => toasts.release(toast.id, 'pointer')}
      onfocusin={() => toasts.hold(toast.id, 'focus')}
      onfocusout={() => toasts.release(toast.id, 'focus')}
    >
      <p>{toast.message}</p>
      <button
        class="button button-quiet button-icon button-sm"
        type="button"
        aria-label="Dismiss"
        onclick={() => toasts.dismiss(toast.id)}
      >
        <NavIcon name="close" size={14} />
      </button>
    </div>
  {/each}
</div>

<style>
  .toaster {
    position: fixed;
    z-index: 60;
    right: 1rem;
    bottom: 1rem;
    display: grid;
    width: min(calc(100% - 2rem), 24rem);
    gap: 0.5rem;
    pointer-events: none;
  }

  .toast {
    --tone: var(--success);
    display: flex;
    align-items: center;
    gap: 0.75rem;
    padding: 0.625rem 0.625rem 0.625rem 1rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
    background: var(--surface-raised);
    box-shadow: var(--shadow-popover);
    font-size: var(--text-body-sm);
    pointer-events: auto;
    transition:
      opacity var(--duration-dialog) var(--ease-out),
      transform var(--duration-dialog) var(--ease-out);
  }

  @starting-style {
    .toast {
      opacity: 0;
      transform: translateY(0.75rem) scale(0.97);
    }
  }

  .toast::before {
    content: '';
    width: 0.5rem;
    height: 0.5rem;
    flex: none;
    border-radius: 50%;
    background: var(--tone);
  }

  .toast.info {
    --tone: var(--foreground-muted);
  }

  .toast.warning {
    --tone: var(--warning);
  }

  .toast.danger {
    --tone: var(--danger);
  }

  p {
    min-width: 0;
    flex: 1;
    overflow-wrap: anywhere;
  }

  @media (forced-colors: active) {
    .toast::before {
      border: 1px solid CanvasText;
    }
  }
</style>
