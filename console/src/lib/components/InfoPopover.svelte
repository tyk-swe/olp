<script lang="ts">
  import { onDestroy, tick, type Snippet } from 'svelte';
  import type { ClassValue } from 'svelte/elements';
  import NavIcon from '#lib/components/NavIcon.svelte';

  let {
    label,
    ariaLabel,
    text,
    tone = 'default',
    mono = false,
    openOnHover = true,
    stopPropagation = false,
    class: className,
    panelClass,
    trigger,
    children
  }: {
    label: string;
    ariaLabel?: string;
    text?: string;
    tone?: 'default' | 'warning';
    mono?: boolean;
    openOnHover?: boolean;
    stopPropagation?: boolean;
    class?: ClassValue;
    panelClass?: ClassValue;
    trigger?: Snippet;
    children?: Snippet;
  } = $props();

  const id = $props.id();
  const panelId = `${id}-popover`;
  const triggerId = `${id}-trigger`;

  let triggerEl: HTMLButtonElement | undefined = $state();
  let panelEl: HTMLDivElement | undefined = $state();
  let open = $state(false);
  let pinned = $state(false);
  let closeTimer: ReturnType<typeof setTimeout> | undefined;

  const buttonAriaLabel = $derived(trigger ? ariaLabel : (ariaLabel ?? label));

  function clearCloseTimer() {
    if (closeTimer !== undefined) {
      clearTimeout(closeTimer);
      closeTimer = undefined;
    }
  }

  function panelContainsFocus(): boolean {
    if (!panelEl) return false;
    const active = panelEl.ownerDocument.activeElement;
    return Boolean(active && panelEl.contains(active));
  }

  function place() {
    if (!panelEl || !triggerEl) return;
    const anchor = triggerEl.getBoundingClientRect();
    const width = panelEl.offsetWidth;
    const height = panelEl.offsetHeight;
    const left = Math.max(8, Math.min(anchor.left, window.innerWidth - width - 8));
    const below = anchor.bottom + 6;
    const top = below + height > window.innerHeight ? Math.max(8, anchor.top - height - 6) : below;
    panelEl.style.left = `${left}px`;
    panelEl.style.top = `${top}px`;
  }

  function openPopover(asPinned: boolean) {
    clearCloseTimer();
    if (asPinned) pinned = true;
    if (open) return;
    open = true;
    if (panelEl && typeof panelEl.showPopover === 'function') {
      try {
        panelEl.showPopover();
      } catch {
        // Ignore if already open in top layer.
      }
    }
    void tick().then(place);
  }

  function closePopover(restoreFocus = false) {
    clearCloseTimer();
    const hadFocusInside = restoreFocus && panelContainsFocus();
    open = false;
    pinned = false;
    if (panelEl && typeof panelEl.hidePopover === 'function') {
      try {
        panelEl.hidePopover();
      } catch {
        // Ignore if already closed.
      }
    }
    if (hadFocusInside) {
      triggerEl?.focus();
    }
  }

  function scheduleHoverClose() {
    if (!openOnHover || pinned) return;
    clearCloseTimer();
    closeTimer = setTimeout(() => {
      if (!pinned && !panelContainsFocus()) {
        closePopover(false);
      }
    }, 150);
  }

  function handleTriggerClick(event: MouseEvent) {
    if (stopPropagation) event.stopPropagation();
    if (open && pinned) {
      closePopover(false);
    } else if (open) {
      pinned = true;
    } else {
      openPopover(true);
    }
  }

  function handleTriggerMouseEnter() {
    if (!openOnHover) return;
    clearCloseTimer();
    if (!open) openPopover(false);
  }

  function handleTriggerMouseLeave() {
    scheduleHoverClose();
  }

  function handlePanelMouseEnter() {
    clearCloseTimer();
  }

  function handlePanelMouseLeave() {
    scheduleHoverClose();
  }

  function handleToggle(event: ToggleEvent) {
    if (event.newState === 'open') {
      open = true;
      void tick().then(place);
    } else {
      clearCloseTimer();
      open = false;
      pinned = false;
    }
  }

  function handleWindowKeydown(event: KeyboardEvent) {
    if (!open || event.key !== 'Escape') return;
    event.preventDefault();
    event.stopPropagation();
    closePopover(true);
  }

  onDestroy(() => {
    clearCloseTimer();
  });
</script>

<svelte:window onkeydown={handleWindowKeydown} />

<button
  bind:this={triggerEl}
  id={triggerId}
  type="button"
  class={[
    'info-popover-trigger',
    !trigger && 'info-popover-icon-trigger',
    tone === 'warning' && 'is-warning',
    className
  ]}
  aria-label={buttonAriaLabel}
  aria-expanded={open}
  aria-controls={panelId}
  onclick={handleTriggerClick}
  onmouseenter={handleTriggerMouseEnter}
  onmouseleave={handleTriggerMouseLeave}
>
  {#if trigger}
    {@render trigger()}
  {:else}
    <NavIcon name="info" size={14} />
  {/if}
</button>

<div
  bind:this={panelEl}
  id={panelId}
  class={['info-popover-panel', 'popover-surface', panelClass]}
  popover="auto"
  role="group"
  aria-label={label}
  data-return-focus-id={triggerId}
  ontoggle={handleToggle}
  onmouseenter={handlePanelMouseEnter}
  onmouseleave={handlePanelMouseLeave}
>
  {#if open}
    {#if children}
      {@render children()}
    {:else if text}
      <p class="info-popover-text" class:mono>{text}</p>
    {/if}
  {/if}
</div>

<style>
  .info-popover-trigger {
    display: inline-flex;
    align-items: center;
    gap: 0.25rem;
    max-width: 100%;
    min-width: var(--target-min);
    min-height: var(--target-min);
    padding: 0;
    border: 0;
    border-radius: var(--radius-item);
    background: transparent;
    color: inherit;
    font: inherit;
    text-align: left;
    cursor: pointer;
    vertical-align: baseline;
  }

  .info-popover-trigger:focus-visible {
    outline: 2px solid var(--focus);
    outline-offset: 2px;
  }

  .info-popover-icon-trigger {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: var(--target-min);
    height: var(--target-min);
    flex-shrink: 0;
    color: var(--foreground-muted);
    vertical-align: middle;
  }

  .info-popover-icon-trigger.is-warning {
    color: var(--warning);
  }

  @media (hover: hover) {
    .info-popover-icon-trigger:hover {
      background: var(--surface-hover);
      color: var(--foreground);
    }

    .info-popover-icon-trigger.is-warning:hover {
      background: var(--warning-soft);
      color: var(--warning);
    }
  }

  .info-popover-panel {
    position: fixed;
    inset: auto;
    max-width: min(26rem, calc(100vw - 1rem));
    margin: 0;
    padding: 0.625rem 0.75rem;
    font-size: var(--text-body-sm);
    line-height: 1.45;
  }

  .info-popover-panel:popover-open {
    display: grid;
    gap: 0.5rem;
  }

  .info-popover-text {
    margin: 0;
    color: var(--foreground);
    overflow-wrap: anywhere;
  }

  .info-popover-text.mono {
    font-family: var(--font-mono);
    font-size: var(--text-caption);
  }
</style>
