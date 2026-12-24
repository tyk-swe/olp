<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import { isAlertTone, toasts, type Toast } from '#lib/components/toasts.svelte.js';

  const alertToasts = $derived(toasts.items.filter((toast) => isAlertTone(toast.tone)));
  const statusToasts = $derived(toasts.items.filter((toast) => !isAlertTone(toast.tone)));
</script>

{#snippet toastItem(toast: Toast)}
  <div
    class="toast {toast.tone}"
    role="group"
    onpointerenter={() => toasts.hold(toast.id, 'pointer')}
    onpointerleave={() => toasts.release(toast.id, 'pointer')}
    onfocusin={() => toasts.hold(toast.id, 'focus')}
    onfocusout={() => toasts.release(toast.id, 'focus')}
  >
    <p>{toast.message}</p>
    <Button variant="quiet" icon small aria-label="Dismiss" onclick={() => toasts.dismiss(toast.id)}>
      <NavIcon name="close" size={14} />
    </Button>
  </div>
{/snippet}

<div class="toaster">
  <div class="toast-region" role="alert" aria-atomic="false">
    {#each alertToasts as toast (toast.id)}{@render toastItem(toast)}{/each}
  </div>
  <div class="toast-region" aria-live="polite" aria-atomic="false">
    {#each statusToasts as toast (toast.id)}{@render toastItem(toast)}{/each}
  </div>
</div>

<style>
  .toaster {
    position: fixed;
    z-index: 60;
    right: 1rem;
    bottom: 1rem;
    display: flex;
    flex-direction: column;
    width: min(calc(100% - 2rem), 24rem);
    pointer-events: none;
  }

  .toast-region {
    display: grid;
    gap: 0.5rem;
  }

  .toast-region:not(:empty) + .toast-region:not(:empty) {
    margin-top: 0.5rem;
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
