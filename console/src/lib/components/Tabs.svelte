<script lang="ts">
  import { page } from '$app/state';
  import { slidingIndicator } from '#lib/components/indicator.js';
  import { activeTab, type TabLink } from '#lib/components/tabLinks.js';
  let { tabs, label, active }: { tabs: readonly TabLink[]; label: string; active?: string } = $props();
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
    margin: -0.375rem 0 1.25rem;
    border-bottom: 1px solid var(--border);
    overflow-x: auto;
    scrollbar-width: thin;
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
