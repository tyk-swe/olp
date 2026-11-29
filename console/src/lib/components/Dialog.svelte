<script lang="ts">
  import { onMount, type Snippet } from 'svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';

  let {
    title,
    description,
    placement = 'center',
    size = 'normal',
    dismissOnBackdrop = true,
    busy = false,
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
    children: Snippet<[close: () => void]>;
    canClose?: () => boolean;
    onClose?: () => void;
  } = $props();

  const id = $props.id();
  let dialog: HTMLDialogElement;

  onMount(() => {
    const opener = document.activeElement;
    document.documentElement.classList.add('dialog-open');
    dialog.showModal();
    dialog.querySelector<HTMLElement>('[data-autofocus]')?.focus();
    return () => {
      if (
        !Array.from(document.querySelectorAll('dialog.dialog[open]')).some(
          (other) => other !== dialog
        )
      )
        document.documentElement.classList.remove('dialog-open');
      if (opener instanceof HTMLElement && opener.isConnected) opener.focus();
    };
  });

  const close = () => {
    if (canClose()) dialog.close();
  };

  function settleClose() {
    const exiting = dialog.getAnimations?.({ subtree: false }) ?? [];
    if (!exiting.length) {
      onClose();
      return;
    }
    void Promise.allSettled(
      exiting.map((animation) => animation.finished)
    ).then(() => onClose());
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
    if (!canClose()) event.preventDefault();
  }}
  onclose={settleClose}
  onclickcapture={(event) => {
    if (dialog.open) return;
    event.preventDefault();
    event.stopPropagation();
  }}
  onclick={(event) => {
    if (dismissOnBackdrop && event.target === dialog) close();
  }}
>
  <div class="frame">
    <div class="header-group">
      <header>
        <h2 id="{id}-title">{title}</h2>
        <button
          class="close button button-quiet button-icon button-sm"
          type="button"
          aria-label="Close"
          disabled={busy || undefined}
          onclick={close}
        >
          <NavIcon name="close" size={16} />
        </button>
      </header>
      {#if description}<p id="{id}-description" class="description">
          {description}
        </p>{/if}
    </div>
    <div class="content">{@render children(close)}</div>
  </div>
</dialog>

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
    background: var(--backdrop, rgb(0 0 0 / 48%));
    opacity: 0;
    transition:
      opacity var(--duration-dialog-exit, 200ms) ease-out,
      overlay var(--duration-dialog-exit, 200ms) allow-discrete,
      display var(--duration-dialog-exit, 200ms) allow-discrete;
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

  .close {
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
