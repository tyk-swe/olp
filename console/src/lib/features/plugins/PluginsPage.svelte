<script lang="ts">
  import ProviderBuilds from './builds/ProviderBuilds.svelte';
  import PluginCard from './PluginCard.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { formProblem } from '#lib/editing/validation.js';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import Button from '#lib/components/Button.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import { isEtagMismatch } from '#lib/management/http.js';

  import ReadOnlyNote from '#lib/components/ReadOnlyNote.svelte';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { pluginKeys } from '#lib/features/plugins/api.js';
  import PluginIndexSection from '#lib/features/plugins/PluginIndex.svelte';
  import { indexEntryForDigest, pluginProblem, pluginTitle } from '#lib/features/plugins/pluginIndex.js';
  import {
    approvePlugin,
    getPluginIndex,
    installPlugin,
    listPlugins,
    uninstallPlugin,
    type Plugin
  } from '#lib/features/plugins/api.js';
  import { providerKeys } from '#lib/domain/providers/api.js';

  const access = useRole();
  const canManage = $derived(access.allows('POST /api/v1/plugins'));
  const queryClient = useQueryClient();

  const pluginIndex = createQuery(() => ({
    queryKey: pluginKeys.index(),
    queryFn: ({ signal }) => getPluginIndex(signal)
  }));
  const plugins = createQuery(() => ({ queryKey: pluginKeys.list(), queryFn: ({ signal }) => listPlugins(signal) }));

  let module = $state<File | null>(null);
  const pluginAction = useAction();
  let reviewing = $state('');

  async function refreshPlugins() {
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: pluginKeys.root }),
      queryClient.invalidateQueries({ queryKey: providerKeys.profiles() })
    ]);
  }

  async function run(label: string, action: () => Promise<void>) {
    await pluginAction.run(action, undefined, {
      key: label,
      failure: (cause) =>
        isEtagMismatch(cause)
          ? 'This plugin changed meanwhile. Review it as it is now, then try again.'
          : pluginProblem(cause)
    });
    await refreshPlugins();
  }

  async function install(event: SubmitEvent) {
    event.preventDefault();
    const form = event.currentTarget as HTMLFormElement;
    if (!module) {
      pluginAction.check(formProblem('Choose a plugin module to upload.'));
      return;
    }
    const upload = module;
    await run('install', async () => {
      const { plugin, created } = await installPlugin(upload);
      form.reset();
      module = null;
      if (created) notify(`Installed ${pluginTitle(plugin)}. Review its origins and approve it before it can be used.`);
      else notify(`${pluginTitle(plugin)} is already installed; nothing changed.`, 'info');
    });
  }

  async function approve(plugin: Plugin) {
    await run(`approve-${plugin.digest}`, async () => {
      await approvePlugin(plugin);
      reviewing = '';
      notify(`Approved ${pluginTitle(plugin)}. It may now reach its declared origins.`);
    });
  }

  async function uninstall(plugin: Plugin) {
    if (
      !(await confirmAction({
        title: `Uninstall ${pluginTitle(plugin)}?`,
        body: 'Its module is deleted.',
        confirmLabel: 'Uninstall',
        danger: true
      }))
    )
      return;
    await run(`uninstall-${plugin.digest}`, async () => {
      await uninstallPlugin(plugin);
      if (reviewing === plugin.digest) reviewing = '';
      notify(`Uninstalled ${pluginTitle(plugin)}.`);
    });
  }
</script>

<PageTitle title="Plugins" />

<PageHeader
  title="Plugins"
  description="Add provider profiles, guardrails and route predicates. Uploaded WebAssembly modules run confined, and an owner approves their declared origins before use."
/>
{#if access.allows('GET /api/v1/code/plugin-builds')}
  <section class="card stack-card" aria-labelledby="provider-build-heading">
    <h2 id="provider-build-heading">Code Mode providers</h2>
    <p class="section-help">
      Review immutable runner builds and their permissions separately from the reviewed WebAssembly plugin index.
    </p>
    {#key access.user?.id}
      <ProviderBuilds />
    {/key}
  </section>
{/if}

<FormErrorSummary message={pluginAction.error} />

{#if canManage}
  <section class="card stack-card" aria-labelledby="plugin-install-heading">
    <h2 id="plugin-install-heading">Upload a plugin module</h2>
    <p class="section-help">
      OpenLLMProxy reads the manifest the module declares and holds the plugin until you approve its origins. Upstream
      terms of use are the operator's responsibility.
    </p>
    <form onsubmit={install} novalidate>
      <label class="form-field">
        <span>Plugin module (.wasm)</span><input
          type="file"
          accept=".wasm,application/wasm"
          onchange={(event) => (module = event.currentTarget.files?.[0] ?? null)}
        />
      </label>
      <Button variant="primary" type="submit" busy={pluginAction.key === 'install'}>
        {pluginAction.key === 'install' ? 'Installing…' : 'Install plugin'}
      </Button>
    </form>
  </section>
{:else}
  <ReadOnlyNote>Only owners can install, approve or uninstall plugins.</ReadOnlyNote>
{/if}

<QueryView query={plugins} loading="Loading plugins…" emptyWhen={!plugins.data?.items.length}>
  {#snippet empty()}
    <EmptyState title="No plugins installed">
      Installed plugins and the profiles and origins they declare appear here.
    </EmptyState>
  {/snippet}
  <div class="plugin-list stack">
    {#each plugins.data?.items ?? [] as plugin (plugin.digest)}
      <PluginCard
        {plugin}
        listed={indexEntryForDigest(pluginIndex.data, plugin.digest)}
        {canManage}
        bind:reviewing
        actionKey={pluginAction.key}
        {approve}
        {uninstall}
      />
    {/each}
  </div>
</QueryView>

{#if pluginIndex.data}<PluginIndexSection index={pluginIndex.data} />{/if}

<style>
  form {
    display: flex;
    flex-wrap: wrap;
    align-items: end;
    gap: var(--space);
  }
  form label {
    min-width: min(100%, 20rem);
    flex: 1 1 20rem;
    max-width: 32rem;
  }
  .plugin-list {
    margin-top: 1.5rem;
  }
</style>
