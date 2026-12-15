<script lang="ts">
  import PluginCard from './PluginCard.svelte';
  import type { Plugin, PluginIndex } from '#lib/domain/plugins/api.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { confirmAction } from '#lib/components/confirm.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import { indexEntryForDigest, pluginProblem, pluginTitle } from './pluginIndex.js';
  import { approvePlugin, uninstallPlugin } from './api.js';
  let {
    plugins,
    index,
    canManage,
    refresh
  }: { plugins: Plugin[]; index?: PluginIndex; canManage: boolean; refresh: () => Promise<void> } = $props();
  const pluginAction = useAction(() => refresh());
  let reviewing = $state('');
  async function approve(plugin: Plugin) {
    await pluginAction.run(
      () => approvePlugin(plugin),
      () => {
        reviewing = '';
        notify(`Approved ${pluginTitle(plugin)}.`);
        return refresh();
      },
      { key: `approve-${plugin.digest}`, failure: pluginProblem }
    );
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
    await pluginAction.run(
      () => uninstallPlugin(plugin),
      () => {
        if (reviewing === plugin.digest) reviewing = '';
        notify(`Uninstalled ${pluginTitle(plugin)}.`);
        return refresh();
      },
      { key: `uninstall-${plugin.digest}`, failure: pluginProblem }
    );
  }
</script>

<FormErrorSummary message={pluginAction.error} />
{#each plugins as plugin (plugin.digest)}
  <PluginCard
    {plugin}
    listed={indexEntryForDigest(index, plugin.digest)}
    {canManage}
    bind:reviewing
    actionKey={pluginAction.key}
    {approve}
    {uninstall}
  />
{/each}
