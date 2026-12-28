<script lang="ts">
  import { page } from '$app/state';
  import { slidingIndicator } from '#lib/components/indicator.js';
  import { activeTab, type TabLink } from '#lib/components/tabLinks.js';
  let { tabs, label, active }: { tabs: readonly TabLink[]; label: string; active?: string } = $props();
  const current = $derived(active ?? activeTab(page.url.pathname, tabs)?.href);

  let scroller = $state<HTMLDivElement>();
  let list = $state<HTMLUListElement>();
  let canScrollLeft = $state(false);
  let canScrollRight = $state(false);

  function measure() {
    if (!scroller) return;
    canScrollLeft = scroller.scrollLeft > 1;
    canScrollRight = scroller.scrollLeft + scroller.clientWidth < scroller.scrollWidth - 1;
  }

  $effect(() => {
    const node = scroller;
    const ul = list;
    if (!node) return;
    measure();
    if (typeof ResizeObserver === 'undefined') return;
    const observer = new ResizeObserver(measure);
    observer.observe(node);
    if (ul) observer.observe(ul);
    return () => observer.disconnect();
  });

  $effect(() => {
    const href = current;
    const ul = list;
    if (!href || !ul) return;
    ul.querySelector<HTMLAnchorElement>('a.active')?.scrollIntoView?.({ block: 'nearest', inline: 'nearest' });
    measure();
  });
</script>

{#if tabs.length > 1}
  <nav
    class="tabs"
    aria-label={label}
    data-scroll-left={canScrollLeft || undefined}
    data-scroll-right={canScrollRight || undefined}
  >
    <div class="tabs-scroll" bind:this={scroller} onscroll={measure}>
      <ul bind:this={list} use:slidingIndicator={current}>
        {#each tabs as tab (tab.href)}
          <li>
            <a
              class:active={tab.href === current}
              href={tab.href}
              aria-current={tab.href === current ? 'page' : undefined}
            >
              {tab.label}
            </a>
          </li>
        {/each}
      </ul>
    </div>
  </nav>
{/if}

<style>
  .tabs {
    position: relative;
    min-width: 0;
    margin: -0.375rem 0 1.25rem;
    border-bottom: 1px solid var(--border);
  }

  .tabs::before,
  .tabs::after {
    content: '';
    position: absolute;
    z-index: 2;
    top: 0;
    bottom: 0;
    width: 1.75rem;
    opacity: 0;
    pointer-events: none;
    transition: opacity var(--duration-popover) var(--ease-out);
  }

  .tabs::before {
    left: 0;
    background: linear-gradient(to right, var(--canvas), transparent);
  }

  .tabs::after {
    right: 0;
    background: linear-gradient(to left, var(--canvas), transparent);
  }

  .tabs[data-scroll-left]::before,
  .tabs[data-scroll-right]::after {
    opacity: 1;
  }

  .tabs-scroll {
    overflow-x: auto;
    overscroll-behavior-x: contain;
    scrollbar-width: none;
  }

  .tabs-scroll::-webkit-scrollbar {
    display: none;
  }

  ul {
    position: relative;
    display: flex;
    width: max-content;
    gap: 1.25rem;
  }

  ul:global([data-indicator])::after {
    content: '';
    position: absolute;
    bottom: 0;
    left: 0;
    width: 1px;
    height: 2px;
    background: var(--foreground);
    transform-origin: left;
    transform: translateX(var(--indicator-x, 0px)) scaleX(var(--indicator-w, 0));
  }

  ul:global([data-indicator='sliding'])::after {
    transition: transform var(--duration-dialog) var(--ease-out);
  }

  a {
    display: inline-flex;
    min-height: 2.5rem;
    align-items: center;
    padding: 0 0.125rem;
    border-bottom: 2px solid transparent;
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
    font-weight: 500;
    outline-offset: -2px;
    white-space: nowrap;
  }

  a.active {
    color: var(--foreground);
    border-bottom-color: var(--foreground);
  }

  ul:global([data-indicator]) a.active {
    border-bottom-color: transparent;
  }

  @media (hover: hover) {
    a:hover {
      color: var(--foreground);
    }
  }

  @media (pointer: coarse) {
    a {
      min-height: var(--control-height-touch);
    }
  }

  @media (forced-colors: active) {
    .tabs::before,
    .tabs::after,
    ul::after {
      display: none;
    }

    a.active,
    ul:global([data-indicator]) a.active {
      outline: 2px solid Highlight;
      outline-offset: -2px;
    }
  }
</style>
