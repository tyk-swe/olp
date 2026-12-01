<script lang="ts">
  import { goto } from '$app/navigation';
  import { page } from '$app/state';
  import type { Snippet } from 'svelte';
  import Callout from '#lib/components/Callout.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import Tabs from '#lib/components/Tabs.svelte';
  import { errorMessage } from '#lib/management/http.js';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { useServiceCapabilities } from '#lib/session/serviceCapabilities.svelte.js';
  import { activeTab } from '#lib/components/tabLinks.js';
  import { owningItem, visibleItem } from '#lib/shell/navigation.js';

  let { children, actions }: { children: Snippet; actions?: Snippet } =
    $props();

  const normalizePath = (value: string) =>
    value === '/' ? '/' : value.replace(/\/+$/, '');

  const access = useRole();
  const services = useServiceCapabilities();
  const pathname = $derived(normalizePath(page.url.pathname));
  const item = $derived(owningItem(pathname));
  const isIndex = $derived(
    item !== undefined && pathname === normalizePath(item.href)
  );
  const visible = $derived(
    item && access.user
      ? visibleItem(item, access.user, services.gatewayAvailable)
      : null
  );
  const current = $derived(
    visible ? activeTab(pathname, visible.tabs) : undefined
  );
  const waitingForCapabilities = $derived(
    !current && (services.pending || Boolean(services.error))
  );

  $effect(() => {
    if (visible && !current && isIndex && !services.pending && !services.error)
      // eslint-disable-next-line svelte/no-navigation-without-resolve -- navigation tree hrefs are built with resolve() in navigationTree/.
      void goto(visible.href, { replace: true });
  });
</script>

{#if item}
  <PageTitle
    title={current && current.label !== item.label
      ? `${current.label} · ${item.label}`
      : item.label}
  />
  <PageHeader title={item.label} description={item.description} {actions} />
{/if}
{#if waitingForCapabilities && services.pending}
  <Skeleton label="Loading section…" />
{:else if waitingForCapabilities && services.error}
  <Callout tone="danger" title="Installation capabilities are unavailable">
    {errorMessage(services.error)}
    {#snippet actions()}
      <button
        class="button button-secondary button-sm"
        type="button"
        onclick={() => services.retry()}
      >
        Retry
      </button>
    {/snippet}
  </Callout>
{:else if !visible}
  <EmptyState title="Nothing here for your role">
    Ask an owner for access if you need this page.
  </EmptyState>
{:else}
  <Tabs tabs={visible.tabs} label={item?.label ?? ''} />
  {#if current}
    {@render children()}
  {:else if !isIndex}
    <EmptyState title="Nothing here for your role">
      Ask an owner for access if you need this page.
    </EmptyState>
  {/if}
{/if}
