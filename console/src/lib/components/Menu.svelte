<script lang="ts">
  import type { Snippet } from 'svelte';
  import Button from '#lib/components/Button.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';

  let {
    label,
    trigger,
    children
  }: { label: string; trigger?: Snippet<[{ id: string; popovertarget: string }]>; children: Snippet } = $props();

  const id = $props.id();
  let panel: HTMLDivElement;

  function place(event: ToggleEvent) {
    if (event.newState !== 'open') return;
    const anchor = panel.ownerDocument.getElementById(`${id}-trigger`)?.getBoundingClientRect();
    if (!anchor) return;
    const width = panel.offsetWidth;
    const left = Math.max(8, Math.min(anchor.right - width, innerWidth - width - 8));
    const below = anchor.bottom + 4;
    const top = below + panel.offsetHeight > innerHeight ? Math.max(8, anchor.top - panel.offsetHeight - 4) : below;
    panel.style.left = `${left}px`;
    panel.style.top = `${top}px`;
  }

  function closeOnChoice(event: MouseEvent) {
    if (!(event.target instanceof Element) || !event.target.closest('a, button')) return;
    const hadFocus = panel.contains(panel.ownerDocument.activeElement);
    panel.hidePopover();
    if (hadFocus && !panel.contains(panel.ownerDocument.activeElement)) {
      const active = panel.ownerDocument.activeElement;
      if (!active || active === panel.ownerDocument.body) {
        panel.ownerDocument.getElementById(`${id}-trigger`)?.focus();
      }
    }
  }
</script>

{#if trigger}
  {@render trigger({ id: `${id}-trigger`, popovertarget: `${id}-menu` })}
{:else}
  <Button id="{id}-trigger" class="trigger muted" variant="quiet" icon popovertarget="{id}-menu" aria-label={label}>
    <NavIcon name="more" size={18} />
  </Button>
{/if}
<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_noninteractive_element_interactions (Clicks bubble from the menu's own buttons and links, which handle keyboard activation.) -->
<div
  bind:this={panel}
  id="{id}-menu"
  class="menu popover-surface"
  popover="auto"
  role="group"
  aria-label={label}
  data-return-focus-id="{id}-trigger"
  ontoggle={place}
  onclick={closeOnChoice}
>
  {@render children()}
</div>

<style>
  .menu {
    position: fixed;
    inset: auto;
    min-width: 13rem;
    margin: 0;
    padding: 0.375rem;
    transform-origin: top right;
  }

  .menu:popover-open {
    display: grid;
    gap: 1px;
  }

  .menu :global(:is(a, button)) {
    display: flex;
    min-height: var(--control-height);
    width: 100%;
    align-items: center;
    gap: 0.5rem;
    padding: 0.375rem 0.75rem;
    border-radius: var(--radius-item);
    background: transparent;
    color: var(--foreground);
    font-size: var(--text-body-sm);
    text-align: left;
    text-decoration: none;
  }

  .menu :global(:is(a, button):focus-visible:not(:disabled)) {
    background: var(--surface-hover);
  }

  @media (hover: hover) {
    .menu :global(:is(a, button):hover:not(:disabled)) {
      background: var(--surface-hover);
    }
  }

  .menu :global(:is(a, button):focus-visible) {
    outline-offset: -2px;
  }

  .menu :global(:is(a, button).danger) {
    color: var(--danger);
  }

  .menu :global(:is(a, button).danger:focus-visible:not(:disabled)) {
    background: var(--danger-soft);
  }

  @media (hover: hover) {
    .menu :global(:is(a, button).danger:hover:not(:disabled)) {
      background: var(--danger-soft);
    }
  }

  .menu :global(:is(a, button):disabled) {
    opacity: 0.5;
  }

  .menu :global(hr) {
    margin: 0.25rem 0;
    border-top: 1px solid var(--border-hairline);
  }

  @media (pointer: coarse) {
    .menu :global(:is(a, button)) {
      min-height: var(--control-height-touch);
    }
  }
</style>
