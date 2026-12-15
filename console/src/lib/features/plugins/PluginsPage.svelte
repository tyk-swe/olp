<script lang="ts">
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import Button from '#lib/components/Button.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import SegmentedRadioGroup from '#lib/components/SegmentedRadioGroup.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { activeBuilds, pluginQueries } from '#lib/domain/plugins/queries.js';
  import { pluginKeys } from '#lib/domain/plugins/pluginKeys.js';
  import { providerKeys } from '#lib/domain/providers/api.js';
  import { pluginTitle } from './pluginIndex.js';
  import PluginIndex from './PluginIndex.svelte';
  import WasmPlugins from './WasmPlugins.svelte';
  import WasmUpload from './WasmUpload.svelte';
  import ProviderBuilds from './builds/ProviderBuilds.svelte';
  import CommunityProviders from './builds/CommunityProviders.svelte';
  import CliManifest from './builds/CliManifest.svelte';
  import StageAndApproveDrawer from './builds/StageAndApproveDrawer.svelte';
  import type { StageSource } from './builds/stage.js';
  import type { Build } from '#lib/domain/plugins/api.js';

  const access = useRole();
  const manage = $derived(access.allows('POST /api/v1/plugins'));
  const read = $derived(access.allows('GET /api/v1/plugins'));
  const client = useQueryClient();
  const runtime = createQuery(() => ({ ...pluginQueries.runtime(), enabled: manage }));
  const builds = createQuery(() => ({ ...pluginQueries.builds(), select: activeBuilds, enabled: manage }));
  const plugins = createQuery(() => ({ ...pluginQueries.list(), enabled: read }));
  const index = createQuery(() => ({ ...pluginQueries.index(), enabled: read }));
  let view = $state('installed');
  let search = $state('');
  let kind = $state('all');
  let staging = $state<StageSource>();
  let upload = $state(false);
  const term = $derived(search.trim().toLowerCase());
  const catalog = $derived(view === 'catalog');
  const providers = $derived(manage && kind !== 'wasm');
  const wasm = $derived(read && kind !== 'provider');
  const active = $derived(
    builds.data?.filter((build) =>
      [pluginTitle(build), ...build.manifest.providers].join(' ').toLowerCase().includes(term)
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
  const managed = $derived(runtime.data?.enabled && runtime.data.driver !== 'none');
  const stage = $derived(
    managed
      ? (input: StageSource) => {
          staging = input;
        }
      : undefined
  );

  function onApproved(build: Build) {
    notify(
      build.bundle_digest
        ? `Approved ${pluginTitle(build)}.`
        : `Approved ${pluginTitle(build)}. Pair a runner in Code Mode.`
    );
    staging = undefined;
    void refreshBuilds();
    switchView('installed');
  }

  function switchView(next: string) {
    view = next;
    search = '';
    kind = 'all';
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

<PageTitle title="Plugins" />
<PageHeader title="Plugins">
  {#snippet actions()}
    {#if manage}
      <QueryView query={runtime} loading="Checking runtime…" compact>
        {#if runtime.data}
          {@const info = runtime.data}
          <div class="page-actions" role="status">
            {#if info.driver === 'none'}<StatusBadge label="CLI only" />
            {:else}
              <strong>{info.driver === 'docker' ? 'Docker' : 'Kubernetes'}</strong>
              <StatusBadge
                label={info.healthy ? 'Healthy' : 'Unavailable'}
                tone={info.healthy ? 'success' : 'warning'}
              />
              <small>Idle timeout · {info.idle_timeout_seconds} s</small>
            {/if}
          </div>
        {/if}
      </QueryView>
    {/if}
  {/snippet}
</PageHeader>
{#key access.user?.id}
  <div class="stack">
    <div class="filters">
      <SegmentedRadioGroup
        label="Plugins"
        name="plugin-view"
        value={view}
        items={[
          { value: 'installed', label: 'Installed' },
          { value: 'catalog', label: 'Catalog & Install' }
        ]}
        onChange={switchView}
      />
      <InputField label={catalog ? 'Search catalog' : 'Search installed plugins'} type="search" bind:value={search} />
      {#if read && manage}<SelectField
          label="Kind"
          options={{ all: 'All', provider: 'Provider plugins', wasm: 'WASM extensions' }}
          bind:value={kind}
        />{/if}
    </div>
    {#if catalog}
      {#if manage}
        <section class="card stack-card">
          <h2>Install custom</h2>
          <div class="page-actions">
            {#if stage}
              <Button onclick={() => stage?.({ kind: 'source', source: '' })}>npm / Git URL</Button>
              <Button onclick={() => stage?.({ kind: 'upload' })}>Upload JS/TS/tgz</Button>
            {/if}
            <Button aria-expanded={upload} onclick={() => (upload = !upload)}>Upload .wasm</Button>
          </div>
          {#if upload}<WasmUpload
              installed={() => {
                void refreshWasm();
                switchView('installed');
              }}
            />{/if}
          <CliManifest {onApproved} />
        </section>
      {/if}
      {#if providers}<CommunityProviders {term} {stage} />{/if}
      {#if wasm}
        <QueryView query={index} loading="Loading signed index…">
          {#if index.data}<PluginIndex index={{ ...index.data, items: matches }} />{/if}
        </QueryView>
      {/if}
    {:else}
      {#if providers}
        <QueryView query={builds} loading="Loading provider builds…" keepOnRefreshError>
          <ProviderBuilds builds={active} refresh={refreshBuilds} upgrade={stage} />
        </QueryView>
      {/if}
      {#if wasm}
        <QueryView query={plugins} loading="Loading WASM extensions…" keepOnRefreshError>
          <WasmPlugins plugins={modules} index={index.data} canManage={manage} refresh={refreshWasm} />
        </QueryView>
      {/if}
      {#if (!providers || (builds.isSuccess && !active.length)) && (!wasm || (plugins.isSuccess && !modules.length))}
        <EmptyState title={term || kind !== 'all' ? 'No matching plugins' : 'No plugins installed'} />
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
    display: grid;
    align-items: end;
    grid-template-columns: auto minmax(12rem, 1fr) auto;
    gap: var(--space);
  }
  @media (max-width: 60rem) {
    .filters {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
