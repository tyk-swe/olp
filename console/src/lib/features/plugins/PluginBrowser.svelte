<script lang="ts">
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import FilterStatus from '#lib/components/FilterStatus.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { activeBuilds, pluginQueries, registryByPackage, pluginKeys, type Build } from '#lib/domain/plugins/api.js';
  import { providerKeys } from '#lib/domain/providers/api.js';
  import { pluginTitle } from './pluginIndex.js';
  import PluginIndex from './PluginIndex.svelte';
  import WasmPlugins from './WasmPlugins.svelte';
  import WasmUpload from './WasmUpload.svelte';
  import ProviderBuilds from './builds/ProviderBuilds.svelte';
  import CommunityProviders from '#lib/domain/plugins/CommunityProviders.svelte';
  import AddAccount from './builds/AddAccount.svelte';
  import CliManifest from './builds/CliManifest.svelte';
  import StageAndApproveDrawer from './builds/StageAndApproveDrawer.svelte';
  import type { StageSource } from './builds/stage.js';

  let { onAddAccount }: { onAddAccount?: (build: Build) => void } = $props();
  const access = useRole();
  const manage = $derived(access.allows('POST /api/v1/code/plugin-stage-jobs'));
  const manageWasm = $derived(!onAddAccount && access.allows('POST /api/v1/plugins'));
  const read = $derived(!onAddAccount && access.allows('GET /api/v1/plugins'));
  const client = useQueryClient();
  const runtime = createQuery(() => ({ ...pluginQueries.runtime(), enabled: manage }));
  const builds = createQuery(() => ({ ...pluginQueries.builds(), select: activeBuilds, enabled: manage }));
  const plugins = createQuery(() => ({ ...pluginQueries.list(), enabled: read }));
  const index = createQuery(() => ({ ...pluginQueries.index(), enabled: read }));
  let view = $state('installed');
  let search = $state('');
  let kind = $state('all');
  let staging = $state<StageSource>();
  usePrincipalLifetime(() => {
    staging = undefined;
  });
  let custom = $state(false);
  let upload = $state(false);
  const term = $derived(search.trim().toLowerCase());
  const catalog = $derived(view === 'catalog');
  const providers = $derived(manage && kind !== 'wasm');
  const wasm = $derived(read && kind !== 'provider');
  const canInstall = $derived(providers || (wasm && manageWasm));
  const registry = createQuery(() => ({
    ...pluginQueries.registry(),
    enabled: providers && (catalog || !!builds.data?.some((build) => build.community_package))
  }));
  const packages = $derived(registry.data && registryByPackage(registry.data));
  const active = $derived(
    builds.data?.filter((build) =>
      [
        pluginTitle(build),
        build.community_package,
        packages?.get(build.community_package ?? '')?.name,
        packages?.get(build.community_package ?? '')?.description,
        ...build.manifest.providers
      ]
        .join(' ')
        .toLowerCase()
        .includes(term)
    ) ?? []
  );
  const modules = $derived(
    plugins.data?.items.filter((plugin) =>
      [
        pluginTitle(plugin),
        plugin.manifest.description,
        ...(plugin.manifest.profiles ?? []).map((profile) => profile.id)
      ]
        .join(' ')
        .toLowerCase()
        .includes(term)
    ) ?? []
  );
  const matches = $derived(
    index.data?.items.filter((entry) =>
      [entry.name, entry.description, entry.maintainer, ...entry.releases.flatMap((release) => release.profiles)]
        .join(' ')
        .toLowerCase()
        .includes(term)
    ) ?? []
  );
  const catalogProviders = $derived(
    (registry.data?.items ?? []).filter((item) =>
      [item.package, item.name, item.description, ...item.providers, ...item.auth_types, ...item.suggested_origins]
        .join(' ')
        .toLowerCase()
        .includes(term)
    )
  );
  const filtering = $derived(Boolean(term) || kind !== 'all');
  const visibleCount = $derived(
    catalog
      ? (providers ? catalogProviders.length : 0) + (wasm ? matches.length : 0)
      : (providers ? active.length : 0) + (wasm ? modules.length : 0)
  );
  const statusPending = $derived(
    catalog
      ? Boolean(
          (providers &&
            (registry.isPending ||
              registry.isError ||
              registry.isFetching ||
              builds.isPending ||
              builds.isError ||
              builds.isFetching)) ||
          (wasm && (index.isPending || index.isError || index.isFetching))
        )
      : Boolean(
          (providers && (builds.isPending || builds.isError || builds.isFetching)) ||
          (wasm && (plugins.isPending || plugins.isError || plugins.isFetching))
        )
  );
  const managed = $derived(runtime.data?.enabled && runtime.data.healthy && runtime.data.driver !== 'none');
  const stage = $derived(
    managed
      ? (input: StageSource) => {
          staging = input;
        }
      : undefined
  );

  function onApproved(build: Build) {
    const community = staging?.kind === 'community' ? staging.name : undefined;
    notify(
      build.bundle_digest
        ? `Installed ${community ?? pluginTitle(build)}.`
        : `Installed ${pluginTitle(build)}. Pair a runner in Code Mode.`
    );
    staging = undefined;
    client.setQueryData<Build[]>(pluginKeys.builds, (previous) => [
      build,
      ...(previous ?? []).filter((item) => item.id !== build.id)
    ]);
    void refreshBuilds();
    if (!community) switchView('installed');
  }

  function switchView(next: string) {
    view = next;
    search = '';
    custom = false;
    upload = false;
  }
  function refreshBuilds() {
    return client.invalidateQueries({ queryKey: pluginKeys.builds });
  }
  async function refreshWasm() {
    await Promise.all(
      [pluginKeys.list, pluginKeys.index, providerKeys.profiles()].map((queryKey) =>
        client.invalidateQueries({ queryKey })
      )
    );
  }
</script>

{#key access.user?.id}
  <div class="stack">
    <div class="filters">
      <SegmentedRadioGroup
        label="Plugins"
        name="plugin-view"
        value={view}
        items={[
          { value: 'installed', label: 'Installed' },
          { value: 'catalog', label: 'Discover' }
        ]}
        onChange={switchView}
      />
      <div class="search">
        <InputField label={catalog ? 'Search catalog' : 'Search installed plugins'} type="search" bind:value={search} />
      </div>
      {#if read && manage}<SelectField
          label="Kind"
          options={{ all: 'All', provider: 'Provider plugins', wasm: 'WASM extensions' }}
          bind:value={kind}
        />{/if}
      {#if canInstall}
        <Button aria-expanded={custom} onclick={() => (custom = !custom)}>Custom +</Button>
      {/if}
    </div>
    <FilterStatus
      count={visibleCount}
      {filtering}
      filterKey={`${view}:${term}:${kind}`}
      itemLabel={['plugin', 'plugins']}
      emptyMessage={filtering ? 'No matching plugins' : 'No plugins installed'}
      pending={statusPending}
    />
    {#if providers}
      <QueryView query={runtime} loading="Checking runtime…" compact>
        {#if runtime.data && !managed}
          <div class="page-actions">
            {#if runtime.data.driver === 'none' || !runtime.data.enabled}
              <StatusBadge label="CLI only" />
              <span>Enable Docker or Kubernetes to install here, or approve a CLI manifest under Custom +.</span>
            {:else}
              <span role="alert">
                Check the {runtime.data.driver === 'docker' ? 'Docker' : 'Kubernetes'} runtime to enable installation.
              </span>
              <Button small busy={runtime.isFetching} onclick={() => runtime.refetch()}>Retry</Button>
            {/if}
          </div>
        {/if}
      </QueryView>
    {/if}
    {#if canInstall && custom}
      <section class="stack">
        <div class="page-actions">
          {#if providers && stage && runtime.data}
            <Button onclick={() => stage?.({ kind: 'source', source: '' })}>npm / Git URL</Button>
            <Button onclick={() => stage?.({ kind: 'upload' })}>Upload JS/TS/tgz</Button>
            <small>
              {runtime.data.driver === 'docker' ? 'Docker' : 'Kubernetes'} · Idle timeout {runtime.data
                .idle_timeout_seconds} s
            </small>
          {/if}
          {#if wasm && manageWasm}<Button aria-expanded={upload} onclick={() => (upload = !upload)}>
              Upload .wasm
            </Button>{/if}
        </div>
        {#if wasm && manageWasm && upload}<WasmUpload
            installed={() => {
              void refreshWasm();
              switchView('installed');
            }}
          />{/if}
        {#if providers}<CliManifest {onApproved} />{/if}
      </section>
    {/if}
    {#if catalog}
      {#if providers}
        <QueryView
          query={registry}
          loading="Loading community providers…"
          failure="The community registry is unavailable. You can still install a custom plugin."
          keepOnRefreshError
        >
          <QueryView query={builds} loading="Checking installed plugins…">
            <CommunityProviders
              {term}
              items={registry.data?.items ?? []}
              builds={builds.data ?? []}
              install={stage ? ({ source, name }) => stage({ kind: 'community', source, name }) : undefined}
              installing={staging?.kind === 'community' ? staging.source : undefined}
            >
              {#snippet account(build)}
                <AddAccount {build} {onAddAccount} />
              {/snippet}
            </CommunityProviders>
          </QueryView>
        </QueryView>
      {/if}
      {#if wasm}
        <QueryView query={index} loading="Loading signed index…">
          {#if index.data}<PluginIndex index={{ ...index.data, items: matches }} />{/if}
        </QueryView>
      {/if}
    {:else}
      {#if providers}
        <QueryView query={builds} loading="Loading provider builds…" keepOnRefreshError>
          <ProviderBuilds builds={active} {packages} {onAddAccount} refresh={refreshBuilds} upgrade={stage} />
        </QueryView>
      {/if}
      {#if wasm}
        <QueryView query={plugins} loading="Loading WASM extensions…" keepOnRefreshError>
          <WasmPlugins plugins={modules} index={index.data} canManage={manageWasm} refresh={refreshWasm} />
        </QueryView>
      {/if}
      {#if (!providers || (builds.isSuccess && !active.length)) && (!wasm || (plugins.isSuccess && !modules.length))}
        <EmptyState title={term || kind !== 'all' ? 'No matching plugins' : 'No plugins installed'}>
          {term || kind !== 'all'
            ? 'Clear or adjust the search and filter controls above to see available plugins.'
            : 'Browse the catalog to install provider builds or WASM extensions.'}
        </EmptyState>
      {/if}
    {/if}
  </div>
  {#if staging && runtime.data}
    <StageAndApproveDrawer
      input={staging}
      maxBytes={runtime.data.max_bundle_bytes}
      onClose={() => (staging = undefined)}
      {onApproved}
    />
  {/if}
{/key}

<style>
  .filters {
    display: flex;
    align-items: end;
    flex-wrap: wrap;
    gap: var(--space);
  }
  .search {
    flex: 1 1 14rem;
    min-width: 0;
  }
</style>
