<script lang="ts">
  import { onMount, type Snippet } from 'svelte';
  import Button from '#lib/components/Button.svelte';
  import ConfirmDialog from '#lib/components/ConfirmDialog.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import { toasts } from '#lib/components/toasts.svelte.js';

  let {
    title,
    description,
    placement = 'center',
    size = 'normal',
    dismissOnBackdrop = true,
    busy = false,
    dirty = false,
    badge,
    children,
    canClose = () => true,
    onClose = () => {}
  }: {
    title: string;
    description?: string;
    placement?: 'center' | 'side';
    size?: 'normal' | 'wide';
    dismissOnBackdrop?: boolean;
    busy?: boolean;
    dirty?: boolean;
    badge?: Snippet;
    children: Snippet<[close: () => void]>;
    canClose?: () => boolean;
    onClose?: () => void;
  } = $props();

  const id = $props.id();
  let dialog: HTMLDialogElement;
  let confirmingDiscard = $state(false);

  function resolveReturnFocus(opener: Element | null): HTMLElement | null {
    if (!(opener instanceof HTMLElement)) return null;
    const returnFocusId = opener.closest<HTMLElement>('[data-return-focus-id]')?.dataset.returnFocusId;
    if (returnFocusId) {
      const target = opener.ownerDocument.getElementById(returnFocusId);
      if (target instanceof HTMLElement) return target;
    }
    return opener;
  }

  onMount(() => {
    const opener = resolveReturnFocus(document.activeElement);
    document.documentElement.classList.add('dialog-open');
    dialog.showModal();
    toasts.promote();
    dialog.querySelector<HTMLElement>('[data-autofocus]')?.focus();
    return () => {
      if (!Array.from(document.querySelectorAll('dialog.dialog[open]')).some((other) => other !== dialog))
        document.documentElement.classList.remove('dialog-open');
      if (opener?.isConnected) opener.focus();
    };
  });

  const close = () => {
    if (busy || confirmingDiscard) return;
    if (!canClose()) return;
    if (dirty) {
      confirmingDiscard = true;
      return;
    }
    dialog.close();
  };

  function settleClose(event: Event) {
    if (event.target !== dialog) return;
    const exiting = dialog.getAnimations?.({ subtree: false }) ?? [];
    if (!exiting.length) {
      onClose();
      return;
    }
    void Promise.allSettled(exiting.map((animation) => animation.finished)).then(() => onClose());
  }
</script>

<dialog
  class="dialog {placement}"
  class:wide={size === 'wide'}
  bind:this={dialog}
  aria-labelledby="{id}-title"
  aria-describedby={description ? `${id}-description` : undefined}
  aria-busy={busy || undefined}
  oncancel={(event) => {
    if (event.target !== dialog) return;
    if (busy || confirmingDiscard || !canClose()) {
      event.preventDefault();
      return;
    }
    if (dirty) {
      event.preventDefault();
      confirmingDiscard = true;
    }
  }}
  onclose={settleClose}
  onclick={(event) => {
    if (dismissOnBackdrop && event.target === dialog) close();
  }}
>
  <div class="frame">
    <div class="header-group">
      <header>
        <div class="title-row">
          <h2 id="{id}-title">{title}</h2>
          {#if badge}{@render badge()}{/if}
        </div>
        <Button class="close" variant="quiet" icon small aria-label="Close" disabled={busy} onclick={close}>
          <NavIcon name="close" size={16} />
        </Button>
      </header>
      {#if description}<p id="{id}-description" class="description">
          {description}
        </p>{/if}
    </div>
    <div class="content">{@render children(close)}</div>
  </div>
</dialog>

{#if confirmingDiscard}
  <ConfirmDialog
    title="Discard unsaved changes?"
    body="Your edits will be lost if you close this dialog."
    confirmLabel="Discard changes"
    danger
    onSettle={(confirmed) => {
      if (confirmed) {
        confirmingDiscard = false;
        dialog.close();
      }
    }}
    onClose={() => {
      confirmingDiscard = false;
    }}
  />
{/if}

<style>
  :global(html.dialog-open) {
    overflow: hidden;
  }

  .dialog {
    position: fixed;
    inset: 0;
    max-width: none;
    max-height: none;
    padding: 0;
    border: 1px solid var(--border);
    background: var(--surface-raised);
    color: var(--foreground);
    box-shadow: var(--shadow-overlay);
    font-size: var(--text-body-sm);
    font-weight: 400;
    text-align: start;
    white-space: normal;
    overscroll-behavior: contain;
    opacity: 0;
    transition:
      opacity var(--duration-dialog-exit) var(--ease-out),
      transform var(--duration-dialog-exit) var(--ease-out),
      overlay var(--duration-dialog-exit) allow-discrete,
      display var(--duration-dialog-exit) allow-discrete;
  }

  .dialog[open] {
    opacity: 1;
    transform: none;
    transition-duration: var(--duration-dialog);
  }

  .dialog::backdrop {
    background: var(--backdrop);
    opacity: 0;
    transition:
      opacity var(--duration-dialog-exit) ease-out,
      overlay var(--duration-dialog-exit) allow-discrete,
      display var(--duration-dialog-exit) allow-discrete;
  }

  .dialog[open]::backdrop {
    opacity: 1;
  }

  .center {
    width: min(calc(100% - 2rem), 32rem);
    height: fit-content;
    max-height: calc(100dvh - 4rem);
    margin: auto;
    border-radius: var(--radius-panel);
    transform: translateY(0.5rem) scale(0.97);
  }

  .center.wide {
    width: min(calc(100% - 2rem), 52rem);
  }

  .side {
    inset: 0 0 0 auto;
    width: min(100%, 36rem);
    height: 100dvh;
    margin: 0 0 0 auto;
    border-width: 0 0 0 1px;
    transform: translateX(2rem);
  }

  .side.wide {
    width: min(100%, 48rem);
  }

  @starting-style {
    .dialog[open],
    .dialog[open]::backdrop {
      opacity: 0;
    }

    .center[open] {
      transform: translateY(0.5rem) scale(0.97);
    }

    .side[open] {
      transform: translateX(2rem);
    }
  }

  .frame {
    display: flex;
    max-height: inherit;
    height: 100%;
    flex-direction: column;
  }

  .center .frame {
    max-height: calc(100dvh - 4rem - 2px);
  }

  .header-group {
    padding: 1.25rem 1.5rem 0.5rem;
  }

  header {
    display: flex;
    align-items: start;
    justify-content: space-between;
    gap: 1rem;
  }

  .title-row {
    display: flex;
    align-items: center;
    gap: 0.625rem;
    min-width: 0;
    flex-wrap: wrap;
  }

  h2 {
    min-width: 0;
    font-size: 1.125rem;
    font-weight: 600;
    letter-spacing: -0.015em;
    line-height: 1.35;
    overflow-wrap: anywhere;
  }

  .description {
    padding-top: 0.25rem;
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
  }

  .content {
    min-height: 0;
    flex: 1 1 auto;
    overflow-y: auto;
    overscroll-behavior: contain;
    padding: 0.75rem 1.5rem 1.5rem;
  }

  .content:has(:global(.form-actions.is-sticky)) {
    scroll-padding-bottom: var(--scroll-padding-sticky-actions);
  }

  header :global(.close) {
    margin: -0.25rem -0.5rem 0 0;
  }

  @media (max-width: 40rem) {
    .center {
      max-height: calc(100dvh - 1.5rem);
    }

    .center .frame {
      max-height: calc(100dvh - 1.5rem - 2px);
    }

    .header-group {
      padding-inline: 1.125rem;
    }

    .content {
      padding-inline: 1.125rem;
    }
  }

  @media (forced-colors: active) {
    .dialog::backdrop {
      background: Canvas;
    }

    .dialog[open]::backdrop {
      opacity: 0.85;
    }
  }
</style>
