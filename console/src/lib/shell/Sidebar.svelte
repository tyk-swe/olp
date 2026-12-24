<script lang="ts">
  import { page } from '$app/state';
  import { tick } from 'svelte';
  import type { SessionUser } from '#lib/session/api.js';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  import InstallationSwitcher from '#lib/shell/installations/InstallationSwitcher.svelte';
  import Button from '#lib/components/Button.svelte';
  import Menu from '#lib/components/Menu.svelte';
  import InstallationMark from '#lib/shell/branding/InstallationMark.svelte';
  import { productName, useBranding } from '#lib/shell/branding/api.js';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import { toasts } from '#lib/components/toasts.svelte.js';
  import { stateTitle } from '#lib/format.js';
  import { isApplePlatform } from '#lib/platform.js';
  import ThemeToggle from '#lib/shell/theme/ThemeToggle.svelte';
  import {
    hiddenOptionalSections,
    owningItem,
    sectionForItem,
    visibleItem,
    visibleSections,
    type VisibleItem,
    type VisibleSection
  } from '#lib/shell/navigation.js';
  import { OVERVIEW, PLAYGROUND, PROFILE, SETTINGS } from '#lib/shell/navigationTree.js';
  import { useSidebarState } from '#lib/shell/sidebarState.svelte.js';

  let {
    user,
    signingOut,
    onSignOut,
    onSearch,
    onNavigate = () => {},
    sidebarState = useSidebarState()
  }: {
    user: SessionUser;
    signingOut: boolean;
    onSignOut: () => void;
    onSearch: () => void;
    onNavigate?: () => void;
    sidebarState?: ReturnType<typeof useSidebarState>;
  } = $props();

  const id = $props.id();
  const branding = useBranding();
  const services = useServiceCapabilities();

  const capabilityVisibility = $derived({
    agentsActive: services.agentsActive,
    codeModeActive: services.codeModeActive
  });
  const sections = $derived(visibleSections(user, capabilityVisibility));
  const optionalSections = $derived(hiddenOptionalSections(user, capabilityVisibility));
  const pinned = $derived(
    [OVERVIEW, PLAYGROUND].map((item) => visibleItem(item, user)).filter((item): item is VisibleItem => item !== null)
  );
  const settings = $derived(visibleItem(SETTINGS, user));
  const current = $derived(owningItem(page.url.pathname));
  const currentSection = $derived(sectionForItem(current));
  let navigation = $state<HTMLElement>();

  $effect(() => {
    if (!currentSection) return;
    if (currentSection.optional) sidebarState.revealOptional();
    sidebarState.expand(currentSection.id);
  });

  $effect(() => {
    if (!current) return;
    void tick().then(() => {
      navigation?.querySelector('[aria-current="page"]')?.scrollIntoView?.({ block: 'nearest' });
    });
  });
  const isMac = isApplePlatform();
</script>

{#snippet link(entry: VisibleItem)}
  <li>
    <a
      href={entry.href}
      class:active={current === entry.item}
      aria-current={current === entry.item ? 'page' : undefined}
      onclick={onNavigate}
    >
      <NavIcon name={entry.item.icon} size={15} />
      <span>{entry.item.label}</span>
    </a>
  </li>
{/snippet}

{#snippet sectionGroup(section: VisibleSection)}
  {@const expanded = sidebarState.isExpanded(section)}
  {@const listId = `${id}-section-${section.id}`}
  <div class="nav-section">
    <h2>
      <button
        type="button"
        class="section-toggle"
        class:collapsed={!expanded}
        aria-expanded={expanded}
        aria-controls={listId}
        onclick={() => sidebarState.toggle(section)}
      >
        <span>{section.label}</span>
        <NavIcon name="chevron" size={14} />
      </button>
    </h2>
    <ul id={listId} hidden={!expanded}>
      {#each section.items as entry (entry.item.href)}{@render link(entry)}{/each}
    </ul>
  </div>
{/snippet}

<div class="sidebar">
  <div class="identity">
    <InstallationMark size={24} />
    <InstallationSwitcher name={branding.data?.name ?? productName} />
  </div>

  <Button class="search" small onclick={onSearch}>
    <NavIcon name="search" size={16} />
    <span>Search</span>
    <kbd>{isMac ? '⌘' : 'Ctrl'} K</kbd>
  </Button>

  <nav aria-label="Primary" bind:this={navigation}>
    <ul class="pinned">
      {#each pinned as entry (entry.item.href)}{@render link(entry)}{/each}
    </ul>
    {#each sections as section (section.id)}
      {@render sectionGroup(section)}
    {/each}
    {#if optionalSections.length}
      {@const optionalId = `${id}-optional-modules`}
      <div class="more-modules">
        <button
          type="button"
          class="more-toggle"
          class:open={sidebarState.moreModulesOpen}
          aria-expanded={sidebarState.moreModulesOpen}
          aria-controls={optionalId}
          onclick={() => sidebarState.toggleMoreModules()}
        >
          <NavIcon name="plus" size={14} />
          <span class="more-copy">
            <strong>More modules</strong>
            <small>Agents, Code mode</small>
          </span>
        </button>
        <div id={optionalId} hidden={!sidebarState.moreModulesOpen}>
          {#each optionalSections as section (section.id)}
            {@render sectionGroup(section)}
          {/each}
        </div>
      </div>
    {/if}
  </nav>

  <div class="footer">
    <div class="utilities">
      {#if settings}<ul>{@render link(settings)}</ul>{/if}
      <ThemeToggle />
    </div>
    <div class="account">
      <a
        class="person"
        href={PROFILE.href}
        class:active={current === PROFILE}
        aria-current={current === PROFILE ? 'page' : undefined}
        onclick={onNavigate}
      >
        <span class="avatar" aria-hidden="true">
          {user.display_name.slice(0, 1).toUpperCase()}
        </span>
        <span class="who">
          <strong>{user.display_name}</strong>
          <small>{stateTitle(user.role)}</small>
        </span>
      </a>
      <Menu label="Account">
        <a href={PROFILE.href} onclick={onNavigate}>Your profile</a>
        <button
          type="button"
          class="menu-toggle"
          aria-pressed={toasts.dismissOnly}
          onclick={() => toasts.setDismissOnly(!toasts.dismissOnly)}
        >
          <span>Keep notifications open</span>
          {#if toasts.dismissOnly}<NavIcon name="check" size={14} />{/if}
        </button>
        <hr />
        <button type="button" onclick={onSignOut} disabled={signingOut} aria-busy={signingOut}>
          {signingOut ? 'Signing out…' : 'Sign out'}
        </button>
      </Menu>
    </div>
  </div>
</div>

<style>
  .sidebar {
    display: flex;
    height: 100%;
    flex-direction: column;
    gap: 0.5rem;
    padding: 0.75rem;
  }
  .identity {
    display: flex;
    min-width: 0;
    min-height: var(--control-height);
    align-items: center;
    gap: 0.125rem;
    padding: 0 var(--sidebar-identity-inset, 0) 0 0.375rem;
  }
  .sidebar :global(.search) {
    justify-content: flex-start;
    min-height: 2rem;
    color: var(--foreground-muted);
    font-weight: 400;
  }
  .sidebar :global(.search span) {
    flex: 1;
    text-align: left;
  }
  kbd {
    padding: 0.0625rem 0.25rem;
    border: 1px solid var(--border);
    border-radius: 0.25rem;
    line-height: 1.25;
    color: var(--foreground-subtle);
    font-family: var(--font-sans);
    font-size: var(--text-caption);
  }
  nav {
    min-height: 0;
    flex: 1;
    margin: 0 -0.75rem;
    padding: 0.125rem 0.75rem 0.5rem;
    overflow-y: auto;
    scrollbar-width: thin;
  }
  .nav-section {
    margin-top: 0.4375rem;
  }
  h2 {
    margin: 0;
  }
  .section-toggle {
    display: flex;
    width: 100%;
    min-height: 1.5rem;
    align-items: center;
    justify-content: space-between;
    gap: 0.375rem;
    padding: 0.125rem 0.625rem;
    border-radius: var(--radius-item);
    color: var(--foreground-subtle);
    font-size: 0.6875rem;
    font-weight: 600;
    letter-spacing: 0.05em;
    text-transform: uppercase;
  }
  .section-toggle :global(.icon) {
    flex: none;
    transition: transform var(--duration-press) var(--ease-out);
  }
  .section-toggle.collapsed :global(.icon) {
    transform: rotate(-90deg);
  }
  .more-modules {
    margin-top: 0.625rem;
    padding-top: 0.5rem;
    border-top: 1px solid var(--border-hairline);
  }
  .more-toggle {
    display: flex;
    width: 100%;
    align-items: flex-start;
    gap: 0.5rem;
    padding: 0.25rem 0.625rem;
    border-radius: var(--radius-item);
    color: var(--foreground-muted);
    text-align: left;
  }
  .more-toggle :global(.icon) {
    flex: none;
    margin-top: 0.1875rem;
    color: var(--foreground-subtle);
    transition: transform var(--duration-press) var(--ease-out);
  }
  .more-toggle.open :global(.icon) {
    transform: rotate(45deg);
  }
  .more-copy {
    display: grid;
    min-width: 0;
    line-height: 1.3;
  }
  .more-copy strong {
    color: var(--foreground);
    font-size: var(--text-caption);
    font-weight: 500;
  }
  .more-copy small {
    color: var(--foreground-subtle);
    font-size: 0.6875rem;
    font-weight: 400;
  }
  ul {
    display: grid;
    gap: 1px;
  }
  ul[hidden],
  [hidden] {
    display: none;
  }
  .pinned li a {
    min-height: 1.75rem;
  }
  li a,
  .person {
    display: flex;
    min-height: 1.5625rem;
    align-items: center;
    gap: 0.5rem;
    padding: 0 0.625rem;
    border-radius: var(--radius-item);
    color: var(--foreground);
    font-size: var(--text-control-sm);
    text-decoration: none;
  }
  li a :global(.icon) {
    flex: none;
    color: var(--foreground-subtle);
  }
  @media (hover: hover) {
    li a:hover,
    .person:hover,
    .section-toggle:hover,
    .more-toggle:hover {
      background: color-mix(in srgb, var(--foreground) 4%, transparent);
      color: var(--foreground);
    }
  }
  li a.active,
  .person.active {
    background: var(--foreground);
    color: var(--canvas);
    font-weight: 500;
  }
  li a.active :global(.icon),
  .person.active .who :is(strong, small) {
    color: inherit;
  }
  .footer {
    display: grid;
    gap: 0.375rem;
    padding-top: 0.5rem;
    border-top: 1px solid var(--border);
  }
  .account {
    display: flex;
    align-items: center;
    gap: 0.25rem;
  }
  .person {
    min-width: 0;
    min-height: 2.5rem;
    flex: 1;
  }
  .avatar {
    display: grid;
    width: 1.75rem;
    height: 1.75rem;
    flex: none;
    place-items: center;
    border: 1px solid var(--border);
    border-radius: 50%;
    background: var(--surface);
    color: var(--foreground);
    font-size: var(--text-control-sm);
    font-weight: 600;
  }
  .who {
    display: grid;
    min-width: 0;
    line-height: 1.35;
  }
  .who strong,
  .who small {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
  .who strong {
    color: var(--foreground);
    font-weight: 500;
  }
  .who small {
    color: var(--foreground-subtle);
    font-size: var(--text-caption);
    font-weight: 400;
  }
  .utilities {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.375rem;
  }
  .utilities li a {
    min-height: 1.75rem;
    padding: 0 0.375rem;
    gap: 0.375rem;
  }
  .menu-toggle {
    justify-content: space-between;
  }
  @media (forced-colors: active) {
    li a.active,
    .person.active {
      outline: 2px solid Highlight;
      outline-offset: -2px;
    }
  }
  @media (pointer: coarse) {
    li a,
    .section-toggle,
    .more-toggle,
    .sidebar :global(.search) {
      min-height: var(--control-height-touch);
    }
  }
  @media (max-height: 32rem) {
    .sidebar {
      overflow-y: auto;
      overscroll-behavior: contain;
      scrollbar-width: thin;
    }
    nav {
      flex: 0 0 auto;
      overflow-y: visible;
    }
  }
</style>
