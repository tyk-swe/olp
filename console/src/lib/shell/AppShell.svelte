<script lang="ts">
  import { afterNavigate } from '$app/navigation';
  import { page } from '$app/state';
  import type { Snippet } from 'svelte';
  import type { SessionUser } from '#lib/session/api.js';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  import InstallationMark from '#lib/shell/branding/InstallationMark.svelte';
  import Button from '#lib/components/Button.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import Sidebar from '#lib/shell/Sidebar.svelte';
  import AlertBell from '#lib/features/notifications/AlertBell.svelte';
  import { notify, toasts } from '#lib/components/toasts.svelte.js';
  import { breadcrumbs, paletteEntries } from '#lib/shell/navigation.js';
  import { useRole } from '#lib/session/useRole.svelte.js';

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
  const access = useRole();
  const canViewAlerts = $derived(access.allows('GET /api/v1/notifications/alerts/count'));
  const capabilityVisibility = $derived({
    agentsActive: services.agentsActive,
    codeModeActive: services.codeModeActive
  });
  const crumbs = $derived(breadcrumbs(page.url.pathname, user));
  let paletteOpen = $state(false);
  let drawer = $state<HTMLDialogElement>();
  let drawerOpen = $state(false);

  afterNavigate(() => drawer?.close());

  function shortcut(event: KeyboardEvent) {
    if (event.key.toLowerCase() !== 'k' || !(event.metaKey || event.ctrlKey)) return;
    event.preventDefault();
    paletteOpen = !paletteOpen;
  }

  function loadPalette() {
    return import('./CommandPalette.svelte').catch(() => {
      paletteOpen = false;
      notify('Search could not be loaded. Please try again.', 'danger');
    });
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
    <header class="topbar" class:bare={crumbs.length < 2 && !canViewAlerts}>
      <Button
        class="menu-button"
        variant="quiet"
        icon
        aria-label="Open navigation"
        aria-haspopup="dialog"
        onclick={() => {
          drawerOpen = true;
          drawer?.showModal();
          toasts.promote();
        }}
      >
        <NavIcon name="menu" />
      </Button>
      <span class="mobile-brand" aria-hidden="true">
        <InstallationMark size={20} />
      </span>
      {#if crumbs.length}
        {@const collapsedMobile = crumbs.length > 2}
        <nav class="crumbs" class:collapsed-mobile={collapsedMobile} aria-label="Breadcrumb">
          <ol>
            {#each crumbs as crumb, index (index)}
              {@const isCurrent = index === crumbs.length - 1}
              {@const isParent = collapsedMobile && index === crumbs.length - 2}
              {@const isAncestor = collapsedMobile && index < crumbs.length - 2}
              <li class:crumb-ancestor={isAncestor} class:crumb-parent={isParent}>
                {#if crumb.href && !isCurrent}<a href={crumb.href}>
                    {#if isParent}<span class="crumb-back" aria-hidden="true">
                        <NavIcon name="chevron" size={14} />
                      </span>{/if}
                    <span class="crumb-label">{crumb.label}</span>
                  </a>{:else}<span class="crumb-label" aria-current={isCurrent ? 'page' : undefined}>
                    {crumb.label}
                  </span>{/if}
              </li>
            {/each}
          </ol>
        </nav>
      {/if}
      <div class="topbar-actions">
        <AlertBell />
        <Button class="search-button" variant="quiet" icon aria-label="Search the console" onclick={openSearch}>
          <NavIcon name="search" />
        </Button>
      </div>
    </header>

    <main id="main-content" tabindex="-1">
      {#if signOutError}
        <div class="problem-banner" role="alert">
          <div>
            <strong>Sign out failed</strong>
            <p>{signOutError} Your session may still be active.</p>
          </div>
          <Button onclick={onSignOut}>Try again</Button>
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
  <Button class="close" variant="quiet" icon aria-label="Close navigation" onclick={() => drawer?.close()}>
    <NavIcon name="close" />
  </Button>
  {#if drawerOpen}{@render sidebar(() => drawer?.close())}{/if}
</dialog>

{#if paletteOpen}
  {#await loadPalette() then palette}
    {#if palette}
      {@const CommandPalette = palette.default}
      <CommandPalette entries={paletteEntries(user, capabilityVisibility)} onClose={() => (paletteOpen = false)} />
    {/if}
  {/await}
{/if}

<style>
  .shell {
    display: grid;
    min-height: 100dvh;
    grid-template-columns: 14rem minmax(0, 1fr);
  }
  .rail-cell {
    border-right: 1px solid var(--border);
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
    min-height: var(--topbar-height);
    align-items: center;
    gap: 0.5rem;
    padding: 0 2rem;
    border-bottom: 1px solid var(--border-hairline);
    background: var(--canvas);
  }
  .crumbs {
    position: relative;
    min-width: 0;
    flex: 1;
  }
  .crumbs ol {
    display: flex;
    min-width: 0;
    align-items: center;
    gap: 0.5rem;
    font-size: var(--text-control-sm);
  }
  .crumbs li {
    display: flex;
    min-width: 0;
    align-items: center;
    color: var(--foreground-muted);
  }
  .crumbs li + li::before {
    content: '/';
    flex-shrink: 0;
    margin-right: 0.5rem;
    color: var(--border-strong);
  }
  .crumbs a {
    display: inline-flex;
    align-items: center;
    gap: 0.25rem;
    min-width: var(--target-min);
    min-height: var(--target-min);
    max-width: 100%;
    color: var(--foreground-muted);
    text-decoration: none;
  }
  .crumb-label {
    min-width: 0;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .crumb-back {
    display: none;
    flex-shrink: 0;
    color: var(--foreground-subtle);
    transform: rotate(90deg);
  }
  @media (hover: hover) {
    .crumbs a:hover {
      color: var(--foreground);
    }
    .crumbs a:hover .crumb-back {
      color: var(--foreground);
    }
  }
  .crumbs [aria-current='page'] {
    color: var(--foreground);
    font-weight: 500;
  }
  .topbar :global(:is(.menu-button, .search-button)),
  .mobile-brand {
    display: none;
  }
  .topbar-actions {
    display: flex;
    align-items: center;
    gap: 0.25rem;
    margin-left: auto;
  }
  main {
    width: 100%;
    max-width: var(--page-max);
    margin: 0 auto;
    padding: 1.75rem 2rem 4rem;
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
  .drawer :global(.close) {
    position: absolute;
    z-index: 1;
    top: 0.625rem;
    right: 0.625rem;
  }
  @media (min-width: 64.001rem) {
    .column:has(> .topbar.bare) {
      --topbar-height: 0rem;
    }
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
    .topbar :global(:is(.menu-button, .search-button)) {
      display: inline-flex;
    }
    .mobile-brand {
      display: block;
    }
    main {
      padding: 1rem 1rem 3rem;
    }
  }
  @media (max-width: 40rem) {
    .crumbs.collapsed-mobile:not(:has(.crumb-ancestor:focus-within)) li.crumb-ancestor {
      position: absolute;
      width: 1px;
      height: 1px;
      padding: 0;
      margin: -1px;
      overflow: hidden;
      clip: rect(0, 0, 0, 0);
      white-space: nowrap;
      border: 0;
    }
    .crumbs.collapsed-mobile:not(:has(.crumb-ancestor:focus-within)) li.crumb-parent::before {
      content: none;
    }
    .crumbs.collapsed-mobile:not(:has(.crumb-ancestor:focus-within)) .crumb-back {
      display: inline-flex;
      align-items: center;
    }
  }
  @media (max-height: 32rem) {
    .drawer {
      overflow-y: auto;
      scrollbar-width: thin;
    }
    .drawer :global(.sidebar) {
      height: auto;
      min-height: 100%;
      overflow-y: visible;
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
