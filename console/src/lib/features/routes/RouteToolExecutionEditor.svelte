<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { errorMessage } from '#lib/management/http.js';
  import RunLimits from '#lib/features/budgets/RunLimits.svelte';
  import type { RouteDraftEditorState } from './routeDraftEditor.svelte';
  import type { RouteBehavior } from './routeBehavior';

  let { editor }: { editor: RouteDraftEditorState } = $props();

  const selected = $derived(editor.behavior.toolsets ?? []);
  const project = $derived(
    editor.isNew ? editor.projectId : (editor.draft.data?.project_id ?? '')
  );
  const available = $derived(
    (editor.toolsets.data ?? []).filter(
      (toolset) =>
        !toolset.retired &&
        toolset.revision_id &&
        (!project || toolset.project_id === project)
    )
  );
  const unavailable = $derived(
    selected.filter((id) => !available.some((toolset) => toolset.id === id))
  );

  const executionLabels: Record<
    NonNullable<RouteBehavior['tool_execution']>,
    string
  > = { '': 'Client', gateway: 'Gateway' };

  function setExecution(value: string) {
    editor.behavior = {
      ...editor.behavior,
      tool_execution: value === 'gateway' ? 'gateway' : '',
      toolsets: value === 'gateway' ? selected : [],
      run_limits: value === 'gateway' ? editor.behavior.run_limits : null,
      responses_mcp_items:
        value === 'gateway' && editor.behavior.responses_mcp_items
    };
    editor.touch();
  }

  function selectToolset(id: string, checked: boolean) {
    editor.behavior = {
      ...editor.behavior,
      toolsets: checked
        ? [...selected, id]
        : selected.filter((value) => value !== id)
    };
    editor.touch();
  }
</script>

<section class="card stack-card" aria-labelledby="route-workflow-heading">
  <h2 id="route-workflow-heading">Tool execution</h2>
  <div class="form-field">
    <label for="route-tool-execution">Who executes tools?</label>
    <select
      id="route-tool-execution"
      value={editor.behavior.tool_execution ?? ''}
      onchange={(event) => setExecution(event.currentTarget.value)}
      disabled={!editor.canManage || Boolean(editor.busy)}
    >
      {#each Object.entries(executionLabels) as [value, label] (value)}
        <option {value}>{label}</option>
      {/each}
    </select>
    <small>
      Gateway execution uses published read-only tools on transformed inference
      routes. Callers can choose a subset of the allowed toolsets.
    </small>
  </div>
  {#if editor.behavior.tool_execution === 'gateway'}
    <RunLimits
      prefix="route-run"
      value={editor.behavior.run_limits}
      disabled={!editor.canManage || Boolean(editor.busy)}
      onChange={(run_limits) => {
        editor.behavior = { ...editor.behavior, run_limits };
        editor.touch();
      }}
    />
    <label class="check-field">
      <input
        type="checkbox"
        checked={editor.behavior.responses_mcp_items ?? false}
        onchange={(event) => {
          editor.behavior = {
            ...editor.behavior,
            responses_mcp_items: event.currentTarget.checked
          };
          editor.touch();
        }}
        disabled={!editor.canManage || Boolean(editor.busy)}
      />
      Responses clients support MCP output items
    </label>
    {#if editor.fidelity.mode !== 'transformed'}
      <p class="inline-problem" role="alert">
        Choose transformed fidelity for gateway tool execution.
      </p>
    {/if}
    {#if editor.toolsets.isError}
      <Callout tone="danger">
        Could not load toolsets. {errorMessage(editor.toolsets.error)}
        {#snippet actions()}
          <button
            class="button button-secondary button-sm"
            type="button"
            onclick={() => editor.toolsets.refetch()}
          >
            Retry
          </button>
        {/snippet}
      </Callout>
    {/if}
    <fieldset disabled={!editor.canManage || Boolean(editor.busy)}>
      <legend>Allowed published toolsets</legend>
      {#if editor.toolsets.isPending}
        <Skeleton label="Loading published toolsets…" rows={2} />
      {:else if available.length === 0 && unavailable.length === 0}
        <p class="section-help">
          No published toolsets are available for this project.
        </p>
      {/if}
      {#each available as toolset (toolset.id)}
        <label class="check-field">
          <input
            type="checkbox"
            checked={selected.includes(toolset.id)}
            onchange={(event) =>
              selectToolset(toolset.id, event.currentTarget.checked)}
          />
          <span>{toolset.name} <code>{toolset.id}</code></span>
        </label>
      {/each}
      {#each unavailable as id (id)}
        <label class="check-field">
          <input
            type="checkbox"
            checked
            onchange={(event) => selectToolset(id, event.currentTarget.checked)}
          />
          <span>Unavailable toolset <code>{id}</code></span>
        </label>
      {/each}
    </fieldset>
  {/if}
</section>

<style>
  fieldset {
    display: grid;
    gap: 0.5rem;
    margin: 0;
    padding: 0;
  }
  legend {
    margin-bottom: 0.375rem;
    font-weight: 500;
  }
</style>
