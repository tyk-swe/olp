<script lang="ts">
  import { afterNavigate } from '$app/navigation';
  import { page } from '$app/state';
  import type { Snippet } from 'svelte';
  import type { SessionUser } from '#lib/session/api.js';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  import InstallationMark from '#lib/shell/branding/InstallationMark.svelte';
  import CommandPalette from '#lib/shell/CommandPalette.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import Sidebar from '#lib/shell/Sidebar.svelte';
  import { breadcrumbs, paletteEntries } from '#lib/shell/navigation.js';

  let {
    children,
    user,
    signingOut = false,
    signOutError = '',
    onSignOut
  }: {
    children: Snippet;
    user: SessionUser;
    signingOut?: boolean;
    signOutError?: string;
    onSignOut: () => void;
  } = $props();

  const services = useServiceCapabilities();
  const crumbs = $derived(
    breadcrumbs(page.url.pathname, user, services.gatewayAvailable)
  );
  let paletteOpen = $state(false);
  let drawer = $state<HTMLDialogElement>();
  let drawerOpen = $state(false);

  afterNavigate(() => drawer?.close());

  function shortcut(event: KeyboardEvent) {
    if (event.key.toLowerCase() !== 'k' || !(event.metaKey || event.ctrlKey))
      return;
    event.preventDefault();
    paletteOpen = !paletteOpen;
  }

  function openSearch() {
    drawer?.close();
    paletteOpen = true;
  }

  async function releaseDrawer(dialog: HTMLDialogElement) {
    const exiting = dialog.getAnimations?.({ subtree: false }) ?? [];
    await Promise.allSettled(exiting.map((animation) => animation.finished));
    if (!dialog.open) drawerOpen = false;
  }
</script>

<svelte:window onkeydown={shortcut} />

<a class="skip-link" href="#main-content">Skip to main content</a>

{#snippet sidebar(onNavigate?: () => void)}
  <Sidebar {user} {signingOut} {onSignOut} onSearch={openSearch} {onNavigate} />
{/snippet}

<div class="shell">
  <div class="rail-cell"><aside class="rail">{@render sidebar()}</aside></div>

  <div class="column">
    <header class="topbar" class:bare={crumbs.length < 2}>
      <button
        class="button button-quiet button-icon menu-button"
        type="button"
        aria-label="Open navigation"
        aria-haspopup="dialog"
        onclick={() => {
          drawerOpen = true;
          drawer?.showModal();
        }}
      >
        <NavIcon name="menu" />
      </button>
      <span class="mobile-brand" aria-hidden="true">
        <InstallationMark size={20} />
      </span>
      {#if crumbs.length}
        <nav class="crumbs" aria-label="Breadcrumb">
          <ol>
            {#each crumbs as crumb, index (index)}
              <li>
                {#if crumb.href && index < crumbs.length - 1}<a
                    href={crumb.href}
                  >
                    {crumb.label}
                  </a>{:else}<span
                    aria-current={index === crumbs.length - 1
                      ? 'page'
                      : undefined}
                  >
                    {crumb.label}
                  </span>{/if}
              </li>
            {/each}
          </ol>
        </nav>
      {/if}
      <button
        class="button button-quiet button-icon search-button"
        type="button"
        aria-label="Search the console"
        onclick={openSearch}
      >
        <NavIcon name="search" />
      </button>
    </header>

    <main id="main-content" tabindex="-1">
      {#if signOutError}
        <div class="problem-banner" role="alert">
          <div>
            <strong>Sign out failed</strong>
            <p>{signOutError} Your session may still be active.</p>
          </div>
          <button
            class="button button-secondary"
            type="button"
            onclick={onSignOut}
          >
            Try again
          </button>
        </div>
      {/if}
      {@render children()}
    </main>
  </div>
</div>

<dialog
  class="drawer"
  aria-label="Navigation"
  bind:this={drawer}
  onclose={(event) => void releaseDrawer(event.currentTarget)}
  onclick={(event) => {
    if (event.target === drawer) drawer.close();
  }}
>
  <button
    class="button button-quiet button-icon close"
    type="button"
    aria-label="Close navigation"
    onclick={() => drawer?.close()}
  >
    <NavIcon name="close" />
  </button>
  {#if drawerOpen}{@render sidebar(() => drawer?.close())}{/if}
</dialog>

{#if paletteOpen}
  <CommandPalette
    entries={paletteEntries(user, services.gatewayAvailable)}
    onClose={() => (paletteOpen = false)}
  />
{/if}

<style>
  .shell {
    display: grid;
    min-height: 100dvh;
    grid-template-columns: 14rem minmax(0, 1fr);
  }
  .rail-cell {
    border-right: 1px solid var(--border-hairline);
    background: var(--sidebar);
  }
  .rail {
    position: sticky;
    top: 0;
    height: 100dvh;
  }
  .column {
    display: flex;
    min-width: 0;
    flex-direction: column;
  }
  .topbar {
    position: sticky;
    z-index: 20;
    top: 0;
    display: flex;
    min-height: 3.5rem;
    align-items: center;
    gap: 0.5rem;
    padding: 0 2rem;
    border-bottom: 1px solid var(--border-hairline);
    background: var(--canvas);
  }
  .crumbs {
    min-width: 0;
    flex: 1;
  }
  .crumbs ol {
    display: flex;
    min-width: 0;
    align-items: center;
    gap: 0.5rem;
    font-size: var(--text-body-sm);
  }
  .crumbs li {
    min-width: 0;
    overflow: hidden;
    color: var(--foreground-muted);
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .crumbs li + li::before {
    content: '/';
    margin-right: 0.5rem;
    color: var(--border-strong);
  }
  .crumbs a {
    color: var(--foreground-muted);
    text-decoration: none;
  }
  @media (hover: hover) {
    .crumbs a:hover {
      color: var(--foreground);
    }
  }
  .crumbs [aria-current='page'] {
    color: var(--foreground);
  }
  .menu-button,
  .search-button,
  .mobile-brand {
    display: none;
  }
  .search-button {
    margin-left: auto;
  }
  main {
    width: 100%;
    max-width: var(--page-max);
    margin: 0 auto;
    padding: 2rem 2rem 4rem;
    outline: none;
  }
  .drawer {
    --sidebar-identity-inset: 3rem;
    width: min(18rem, 86vw);
    max-width: none;
    height: 100dvh;
    max-height: none;
    margin: 0;
    padding: 0;
    border-right: 1px solid var(--border);
    border-radius: 0 var(--radius-panel) var(--radius-panel) 0;
    background: var(--sidebar);
    color: var(--foreground);
    overscroll-behavior: contain;
    transform: translateX(-100%);
    transition:
      transform var(--duration-dialog-exit) var(--ease-out),
      overlay var(--duration-dialog-exit) allow-discrete,
      display var(--duration-dialog-exit) allow-discrete;
  }
  .drawer[open] {
    transform: none;
    transition-duration: var(--duration-dialog);
  }
  .drawer::backdrop {
    background: var(--backdrop);
    opacity: 0;
    transition:
      opacity var(--duration-dialog-exit) var(--ease-out),
      overlay var(--duration-dialog-exit) allow-discrete,
      display var(--duration-dialog-exit) allow-discrete;
  }
  .drawer[open]::backdrop {
    opacity: 1;
    transition-duration: var(--duration-dialog);
  }
  @starting-style {
    .drawer[open] {
      transform: translateX(-100%);
    }
    .drawer[open]::backdrop {
      opacity: 0;
    }
  }
  .drawer .close {
    position: absolute;
    z-index: 1;
    top: 0.625rem;
    right: 0.625rem;
  }
  @media (min-width: 64.001rem) {
    .topbar.bare {
      display: none;
    }
  }
  @media (max-width: 64rem) {
    .shell {
      grid-template-columns: minmax(0, 1fr);
    }
    .rail-cell {
      display: none;
    }
    .topbar {
      padding: 0 0.5rem;
    }
    .menu-button,
    .search-button {
      display: inline-flex;
    }
    .mobile-brand {
      display: block;
    }
    main {
      padding: 1.25rem 1rem 3rem;
    }
  }
  @media (forced-colors: active) {
    .drawer::backdrop {
      background: Canvas;
    }
    .drawer[open]::backdrop {
      opacity: 0.85;
    }
  }
</style>
