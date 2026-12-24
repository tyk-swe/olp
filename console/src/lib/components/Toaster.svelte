<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import { isAlertTone, toasts, type Toast } from '#lib/components/toasts.svelte.js';

  const alertToasts = $derived(toasts.items.filter((toast) => isAlertTone(toast.tone)));
  const statusToasts = $derived(toasts.items.filter((toast) => !isAlertTone(toast.tone)));

  let host: HTMLDivElement | undefined;
  let open = false;
  let promotedLayer = 0;

  function supportsPopover(element: HTMLDivElement | undefined): element is HTMLDivElement {
    return Boolean(element && typeof element.showPopover === 'function' && typeof element.hidePopover === 'function');
  }

  function repromote(element: HTMLDivElement, layer: number) {
    try {
      element.hidePopover();
    } catch {
      // Ignore InvalidStateError if already closed or detached.
    }
    try {
      element.showPopover();
      open = true;
      promotedLayer = layer;
    } catch {
      open = false;
    }
  }

  function handleFocusOut(event: FocusEvent) {
    if (!supportsPopover(host) || !open || toasts.items.length === 0) return;
    if (promotedLayer === toasts.layer) return;
    if (event.relatedTarget instanceof Node && host.contains(event.relatedTarget)) return;
    repromote(host, toasts.layer);
  }

  $effect(() => {
    const hasItems = toasts.items.length > 0;
    const layer = toasts.layer;
    if (!supportsPopover(host)) return;

    if (hasItems) {
      if (!open) {
        try {
          host.showPopover();
          open = true;
          promotedLayer = layer;
        } catch {
          open = false;
        }
        return;
      }

      if (layer !== promotedLayer && !host.contains(document.activeElement)) {
        repromote(host, layer);
      }
      return;
    }

    if (open) {
      try {
        host.hidePopover();
      } catch {
        // Ignore InvalidStateError if already closed or detached.
      }
      open = false;
    }
    promotedLayer = layer;
  });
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
    {#if toast.action}
      <a class="toast-action" href={toast.action.href} onclick={() => toasts.dismiss(toast.id)}>
        {toast.action.label}
      </a>
    {/if}
    <Button variant="quiet" icon small aria-label="Dismiss" onclick={() => toasts.dismiss(toast.id)}>
      <NavIcon name="close" size={14} />
    </Button>
  </div>
{/snippet}

<div class="sr-only" role="alert" aria-atomic="false">
  {#each alertToasts as toast (toast.id)}<p>{toast.message}</p>{/each}
</div>
<div class="sr-only" role="status" aria-live="polite" aria-atomic="false">
  {#each statusToasts as toast (toast.id)}<p>{toast.message}</p>{/each}
</div>

<div bind:this={host} class="toaster" popover="manual" onfocusout={handleFocusOut}>
  <div class="toast-region">
    {#each alertToasts as toast (toast.id)}{@render toastItem(toast)}{/each}
  </div>
  <div class="toast-region">
    {#each statusToasts as toast (toast.id)}{@render toastItem(toast)}{/each}
  </div>
</div>

<style>
  .toaster {
    position: fixed;
    z-index: 60;
    inset: auto 1rem 1rem auto;
    width: min(calc(100% - 2rem), 28rem);
    margin: 0;
    padding: 0;
    border: 0;
    background: transparent;
    color: inherit;
    overflow: visible;
    pointer-events: none;
  }

  .toaster:popover-open {
    display: flex;
    flex-direction: column;
  }

  @supports not selector(:popover-open) {
    .toaster {
      display: flex;
      flex-direction: column;
    }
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

  .toast-action {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    min-width: var(--target-min);
    min-height: var(--target-min);
    flex: none;
    color: var(--foreground);
    font-size: var(--text-control-sm);
    font-weight: 500;
    text-decoration: underline;
    text-underline-offset: 0.25rem;
    white-space: nowrap;
  }

  @media (hover: hover) {
    .toast-action:hover {
      color: var(--foreground-muted);
    }
  }

  @media (forced-colors: active) {
    .toast::before {
      border: 1px solid CanvasText;
    }
  }
</style>
