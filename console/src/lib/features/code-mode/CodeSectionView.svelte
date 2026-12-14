<script lang="ts">
  import CodeManagement from './CodeManagement.svelte';
  import RunnerPanel from './runners/RunnerPanel.svelte';
  import CodeDiagnostics from '#lib/features/code-mode/diagnostics/CodeDiagnostics.svelte';
  import { useCodeModeContext } from './codeModeState.svelte';
  import type { CodeManagementKind } from './sections';

  let { view }: { view: CodeManagementKind | 'activity' } = $props();
  const ctx = useCodeModeContext();
</script>

{#if view === 'activity'}
  <CodeDiagnostics projectId={ctx.projectId} allowed={ctx.allowed} />
{:else}
  {#if view === 'accounts'}
    <RunnerPanel projectId={ctx.projectId} canConfigure={ctx.allowed} />
  {/if}
  <CodeManagement
    projectId={ctx.projectId}
    kind={view}
    allowed={ctx.allowed}
    gatewayURL={ctx.gatewayURL}
    onGatewayURLChange={ctx.setGatewayURL}
    onDraftChange={ctx.setDraftDirty}
    onQuickSetup={ctx.openQuickSetup}
  />
{/if}
