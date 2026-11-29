<script lang="ts">
  import { page } from '$app/state';
  import { slidingIndicator } from '#lib/components/indicator.js';
  import { activeTab, type TabLink } from '#lib/components/tabLinks.js';
  let {
    tabs,
    label,
    active
  }: {
    tabs: readonly TabLink[];
    label: string;
    active?: string;
  } = $props();
  const current = $derived(active ?? activeTab(page.url.pathname, tabs)?.href);
</script>

{#if tabs.length > 1}
  <nav class="tabs" aria-label={label}>
    <ul use:slidingIndicator={current}>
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
  </nav>
{/if}

<style>
  .tabs {
    margin: -0.25rem -0.25rem 1.25rem;
    padding: 0.25rem;
    overflow-x: auto;
    scrollbar-width: none;
  }

  ul {
    position: relative;
    isolation: isolate;
    display: flex;
    width: max-content;
    gap: 0.25rem;
  }

  ul::before {
    content: '';
    position: absolute;
    z-index: -1;
    inset: 0;
    background: var(--surface-hover);
    clip-path: inset(
      0 calc(100% - var(--indicator-x, 0px) - var(--indicator-w, 0) * 1px) 0
        var(--indicator-x, 0px) round var(--radius-pill)
    );
    opacity: 0;
  }

  ul:global([data-indicator])::before {
    opacity: 1;
  }

  ul:global([data-indicator='sliding'])::before {
    transition: clip-path var(--duration-dialog) var(--ease-out);
  }

  a {
    display: inline-flex;
    min-height: var(--control-height);
    align-items: center;
    padding: 0 0.875rem;
    border-radius: var(--radius-pill);
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
    font-weight: 500;
    text-decoration: none;
    white-space: nowrap;
  }

  a.active {
    color: var(--foreground);
  }

  @media (hover: hover) {
    a:hover {
      color: var(--foreground);
    }
  }

  a.active {
    background: var(--surface-hover);
  }

  ul:global([data-indicator]) a.active {
    background: transparent;
  }

  @media (pointer: coarse) {
    a {
      min-height: var(--control-height-touch);
    }
  }

  @media (forced-colors: active) {
    ul::before {
      display: none;
    }

    a.active,
    ul:global([data-indicator]) a.active {
      outline: 2px solid Highlight;
      outline-offset: -2px;
    }
  }
</style>
