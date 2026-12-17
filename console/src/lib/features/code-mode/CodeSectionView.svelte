<script lang="ts">
  import CodeManagement from './CodeManagement.svelte';
  import { page } from '$app/state';
  import CodeDiagnostics from '#lib/features/code-mode/diagnostics/CodeDiagnostics.svelte';
  import { useCodeModeContext } from './codeModeState.svelte';
  import type { CodeManagementKind } from './sections';

  let { view }: { view: CodeManagementKind | 'activity' } = $props();
  const ctx = useCodeModeContext();
</script>

{#if view === 'activity'}
  {@const params = page.url.searchParams}
  {@const scoped = params.get('project_id') === ctx.projectId}
  {#key page.url.search}
    <CodeDiagnostics
      projectId={ctx.projectId}
      allowed={ctx.allowed}
      initialRoute={scoped ? (params.get('route_id') ?? '') : ''}
      initialAccount={scoped ? (params.get('account_id') ?? '') : ''}
    />
  {/key}
{:else}
  {@const params = page.url.searchParams}
  <CodeManagement
    projectId={ctx.projectId}
    kind={view}
    allowed={ctx.allowed}
    gatewayURL={ctx.gatewayURL}
    onGatewayURLChange={ctx.setGatewayURL}
    onDraftChange={ctx.setDraftDirty}
    initialRunner={view === 'accounts' && params.get('panel') === 'runners'
      ? { buildId: params.get('build') ?? '', local: params.get('placement') === 'paired' }
      : undefined}
  />
{/if}
