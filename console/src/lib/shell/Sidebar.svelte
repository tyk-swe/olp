<script lang="ts">
  import { page } from '$app/state';
  import type { SessionUser } from '#lib/session/api.js';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  import InstallationSwitcher from '#lib/shell/installations/InstallationSwitcher.svelte';
  import Menu from '#lib/components/Menu.svelte';
  import InstallationMark from '#lib/shell/branding/InstallationMark.svelte';
  import { productName, useBranding } from '#lib/shell/branding/api.js';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import { stateTitle } from '#lib/format.js';
  import ThemeToggle from '#lib/shell/theme/ThemeToggle.svelte';
  import {
    owningItem,
    visibleItem,
    visibleSections,
    type VisibleItem
  } from '#lib/shell/navigation.js';
  import {
    OVERVIEW,
    PLAYGROUND,
    PROFILE,
    SETTINGS
  } from '#lib/shell/navigationTree/pinned.js';

  let {
    user,
    signingOut,
    onSignOut,
    onSearch,
    onNavigate = () => {}
  }: {
    user: SessionUser;
    signingOut: boolean;
    onSignOut: () => void;
    onSearch: () => void;
    onNavigate?: () => void;
  } = $props();

  const services = useServiceCapabilities();
  const branding = useBranding();
  const sections = $derived(visibleSections(user, services.gatewayAvailable));
  const pinned = $derived(
    [OVERVIEW, PLAYGROUND]
      .map((item) => visibleItem(item, user, services.gatewayAvailable))
      .filter((item): item is VisibleItem => item !== null)
  );
  const settings = $derived(
    visibleItem(SETTINGS, user, services.gatewayAvailable)
  );
  const current = $derived(owningItem(page.url.pathname));
  let navigation = $state<HTMLElement>();

  $effect(() => {
    if (!current) return;
    navigation
      ?.querySelector('[aria-current="page"]')
      ?.scrollIntoView?.({ block: 'nearest' });
  });
  const isMac = /(Mac|iPhone|iPad)/i.test(
    globalThis.navigator?.userAgent ?? ''
  );
</script>

{#snippet link(entry: VisibleItem)}
  <li>
    <a
      href={entry.href}
      class:active={current === entry.item}
      aria-current={current === entry.item ? 'page' : undefined}
      onclick={onNavigate}
    >
      <NavIcon name={entry.item.icon} size={18} />
      <span>{entry.item.label}</span>
    </a>
  </li>
{/snippet}

<div class="sidebar">
  <div class="identity">
    <InstallationMark size={22} />
    <InstallationSwitcher name={branding.data?.name ?? productName} />
  </div>

  <button
    class="button button-secondary search"
    type="button"
    onclick={onSearch}
  >
    <NavIcon name="search" size={16} />
    <span>Search</span>
    <kbd>{isMac ? '⌘' : 'Ctrl'} K</kbd>
  </button>

  <nav aria-label="Primary" bind:this={navigation}>
    <ul>
      {#each pinned as entry (entry.item.href)}{@render link(entry)}{/each}
    </ul>
    {#each sections as section (section.label)}
      <h2>{section.label}</h2>
      <ul>
        {#each section.items as entry (entry.item.href)}{@render link(
            entry
          )}{/each}
      </ul>
    {/each}
  </nav>

  <div class="footer">
    {#if settings}<ul>{@render link(settings)}</ul>{/if}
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
        <hr />
        <button
          type="button"
          onclick={onSignOut}
          disabled={signingOut}
          aria-busy={signingOut}
        >
          {signingOut ? 'Signing out…' : 'Sign out'}
        </button>
      </Menu>
    </div>
    <div class="theme"><ThemeToggle /></div>
  </div>
</div>

<style>
  .sidebar {
    display: flex;
    height: 100%;
    flex-direction: column;
    gap: 0.75rem;
    padding: 0.625rem;
  }
  .identity {
    display: flex;
    min-width: 0;
    min-height: var(--control-height);
    align-items: center;
    gap: 0.25rem;
    padding: 0 var(--sidebar-identity-inset, 0) 0 0.5rem;
  }
  .search {
    justify-content: flex-start;
    color: var(--foreground-muted);
    font-weight: 400;
  }
  .search span {
    flex: 1;
    text-align: left;
  }
  kbd {
    color: var(--foreground-subtle);
    font-family: var(--font-sans);
    font-size: var(--text-caption);
  }
  nav {
    min-height: 0;
    flex: 1;
    margin: 0 -0.625rem;
    padding: 0.125rem 0.625rem 0.75rem;
    overflow-y: auto;
    scrollbar-width: thin;
  }
  h2 {
    margin: 1.125rem 0 0.25rem;
    padding: 0 0.625rem;
    color: var(--foreground-subtle);
    font-size: var(--text-caption);
    font-weight: 500;
  }
  ul {
    display: grid;
    gap: 1px;
  }
  li a,
  .person {
    display: flex;
    min-height: 2rem;
    align-items: center;
    gap: 0.625rem;
    padding: 0 0.625rem;
    border-radius: var(--radius-item);
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
    text-decoration: none;
  }
  li a :global(.icon) {
    flex: none;
    color: var(--foreground-subtle);
  }
  @media (hover: hover) {
    li a:hover,
    .person:hover {
      background: color-mix(in srgb, var(--foreground) 4%, transparent);
      color: var(--foreground);
    }
  }
  li a.active,
  .person.active {
    background: color-mix(in srgb, var(--foreground) 8%, transparent);
    color: var(--foreground);
    font-weight: 500;
  }
  li a.active :global(.icon) {
    color: var(--foreground);
  }
  .footer {
    display: grid;
    gap: 0.5rem;
    padding-top: 0.625rem;
    border-top: 1px solid var(--border-hairline);
  }
  .account {
    display: flex;
    align-items: center;
    gap: 0.25rem;
  }
  .person {
    min-width: 0;
    min-height: 2.75rem;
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
  .theme {
    padding: 0 0.25rem;
  }
  @media (pointer: coarse) {
    li a {
      min-height: var(--control-height-touch);
    }
  }
</style>
