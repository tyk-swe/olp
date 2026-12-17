<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import PluginBrowser from '../../plugins/PluginBrowser.svelte';
  import LaunchForm from './LaunchForm.svelte';

  let {
    projectId,
    initialBuild = '',
    busy = $bindable(false),
    onLaunch
  }: { projectId: string; initialBuild?: string; busy: boolean; onLaunch: (id: string) => void } = $props();
  let selected = $derived(initialBuild);
</script>

{#if selected}
  <Button class="self-start" disabled={busy} onclick={() => (selected = '')}>Back to plugins</Button>
  <LaunchForm {projectId} managed initialBuild={selected} bind:busy {onLaunch} />
{:else}
  <PluginBrowser onAddAccount={(build) => (selected = build.id)} />
{/if}
