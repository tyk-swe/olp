<script lang="ts">
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import { resolve } from '$app/paths';
  import Button from '#lib/components/Button.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import Tabs from '#lib/components/Tabs.svelte';
  import { routeTabs } from '#lib/features/routes/routeTabs.js';
  import RouteFidelityEditor from './RouteFidelityEditor.svelte';
  import RouteToolExecutionEditor from './RouteToolExecutionEditor.svelte';
  import RoutePassthroughEditor from './RoutePassthroughEditor.svelte';
  import { focusErrorSummary, focusFormError } from '#lib/editing/focusError.js';
  import RouteTargets from './RouteTargets.svelte';
  import RouteResilienceEditor from './RouteResilienceEditor.svelte';
  import RouteCacheEditor from '#lib/features/routes/cache/RouteCacheEditor.svelte';
  import ConflictNotice from '#lib/components/ConflictNotice.svelte';
  import { RouteDraftEditorState } from './routeDraftEditor.svelte.js';
  import ProjectScopeField from '#lib/domain/projects/ProjectScopeField.svelte';
  import Advanced from '#lib/components/Advanced.svelte';
  import RouteConnectDialog from './RouteConnectDialog.svelte';
  import { isWildcardRouteSlug, wildcardRoutePrefix } from '#lib/routeIdentity.js';
  import { untrack } from 'svelte';
  let { routeId, draft, modelId, cloneId }: { routeId?: string; draft?: boolean; modelId?: string; cloneId?: string } =
    $props();
  const editor = untrack(() => new RouteDraftEditorState(routeId, draft, modelId, cloneId));
  let connectOpen = $state(false);
  const wildcardPrefix = $derived(isWildcardRouteSlug(editor.slug) ? wildcardRoutePrefix(editor.slug) : '');
</script>

<PageTitle title={editor.isNew ? 'New route' : (editor.resource.data?.slug ?? 'Route')} />

<PageHeader
  title={editor.isNew ? 'New route' : (editor.resource.data?.slug ?? 'Route')}
  back={{ href: resolve('routes'), label: 'All routes' }}
>
  {#snippet actions()}
    {#if !editor.isNew && !editor.isDraft && editor.published.data?.state === 'active'}
      <Button variant="secondary" onclick={() => (connectOpen = true)}>
        <NavIcon name="code" size={15} /> Connect
      </Button>
      <a
        class="button button-secondary"
        href={resolve(`playground?route=${encodeURIComponent(editor.published.data.slug)}`)}
      >
        Test in Playground
      </a>
    {/if}
    {#if editor.canManage && editor.isDraft && editor.draft.data}
      {@const draft = editor.draft.data}
      <Button
        variant="danger"
        busy={editor.busy === 'delete'}
        onclick={() => editor.remove(draft)}
        disabled={Boolean(editor.busy)}
      >
        Delete draft
      </Button>
    {/if}
  {/snippet}
</PageHeader>
{#if editor.isDraft && editor.draft.data?.route_id}
  {@const tabs = routeTabs(editor.draft.data.id, editor.draft.data.route_id)}
  <Tabs label="Route" {tabs} active={tabs[0].href} />
{/if}
{#if editor.errorMessage}<div
    class="inline-problem"
    role="alert"
    tabindex="-1"
    data-error-summary
    use:focusErrorSummary
  >
    {editor.errorMessage}
  </div>{/if}
<p class="sr-only" role="status">
  {editor.busy ? 'Operation in progress. Please wait.' : ''}
</p>
<ConflictNotice
  notice={editor.concurrentNotice}
  onReload={editor.reload}
  onOverwrite={editor.canOverwrite ? editor.overwrite : undefined}
  disabled={Boolean(editor.busy)}
/>
{#if !editor.isNew && editor.resource.isError}
  <QueryError query={editor.resource} />
{/if}
{#if editor.isCloning && editor.cloneSource.isError}
  <QueryError query={editor.cloneSource} title="Could not load route to clone" />
{/if}
{#if (!editor.isNew && editor.resource.isPending) || (editor.isCloning && editor.cloneSource.isPending)}
  <Skeleton label={editor.isCloning ? 'Loading route to clone…' : 'Loading route editor…'} rows={8} />
{:else if editor.isNew || editor.resource.data}
  <form
    novalidate
    class="stack"
    aria-busy={Boolean(editor.busy)}
    onsubmit={async (event) => {
      event.preventDefault();
      const root = event.currentTarget.closest('main');
      await editor.save();
      await focusFormError(root);
    }}
  >
    <fieldset class="stack" disabled={Boolean(editor.busy) || !editor.canManage}>
      <section class="card stack-card" aria-labelledby="route-heading">
        <h2 id="route-heading">Route</h2>
        <div class="form-grid">
          <InputField
            label="Model slug"
            hint="Sent by clients as the model name. End with /* for a wildcard prefix route (e.g. team/chat/*)."
            autocomplete="off"
            error={editor.fieldErrors.slug}
            bind:value={editor.slug}
            oninput={editor.touch}
            readonly={!editor.isNew && !editor.isDraft}
          />
          {#if editor.isNew}
            <ProjectScopeField id="route-project" bind:value={editor.projectId} />
          {:else}
            <div class="form-field">
              <span class="muted">Project</span><span>{editor.resource.data?.project_name ?? 'Installation-wide'}</span>
            </div>
          {/if}
        </div>
        {#if wildcardPrefix}
          <p class="wildcard-note" role="status" data-testid="route-wildcard-notice">
            Wildcard prefix route: callers send concrete model names under <code>{wildcardPrefix}</code> (for example,
            <code>{wildcardPrefix}gpt-4o</code>).
          </p>
        {/if}
      </section>
      <RouteTargets {editor} />
      <div>
        <Advanced
          label="Failover, retries & timeouts"
          open={Boolean(editor.fieldErrors.overallTimeoutMs || editor.fieldErrors.maxAttempts)}
        >
          <div class="form-grid">
            <InputField
              label="Overall deadline (ms)"
              type="number"
              min="1"
              max="3600000"
              error={editor.fieldErrors.overallTimeoutMs}
              bind:value={editor.overallTimeoutMs}
              oninput={editor.touch}
              disabled={!editor.canManage}
            />
            <InputField
              label="Max attempts"
              type="number"
              min="1"
              max="32767"
              error={editor.fieldErrors.maxAttempts}
              bind:value={editor.maxAttempts}
              oninput={editor.touch}
              disabled={!editor.canManage}
            />
          </div>

          <RouteResilienceEditor {editor} />
        </Advanced>
        <Advanced label="Caching">
          <RouteCacheEditor {editor} />
        </Advanced>
        <Advanced label="Protocol, fidelity & tool execution">
          <fieldset class="form-field full operations">
            <legend> Supported operations </legend>{#each editor.operationOptions as option (option[0])}<CheckField
                label={option[1]}
                checked={editor.operations.includes(option[0])}
                disabled={!editor.canManage}
                onchange={(event) => editor.toggleOperation(option[0], event.currentTarget.checked)}
              />{/each}
          </fieldset>

          <RouteFidelityEditor {editor} />
          <RouteToolExecutionEditor {editor} />
          <RoutePassthroughEditor {editor} />
        </Advanced>
      </div>
      {#if editor.canManage}
        <div class="form-actions">
          <Button type="submit" variant="primary" busy={editor.busy === 'save'}>Save &amp; publish</Button>
        </div>
      {/if}
    </fieldset>
  </form>
{/if}

{#if connectOpen && !editor.isNew && !editor.isDraft && editor.published.data?.state === 'active'}
  <RouteConnectDialog route={editor.published.data} onClose={() => (connectOpen = false)} />
{/if}

<style>
  form {
    margin-top: 1.5rem;
  }
  fieldset.stack > :global(.stack-card) {
    margin-top: 0;
  }
  .operations {
    grid-template-columns: repeat(auto-fill, minmax(12rem, 1fr));
  }
  .operations legend {
    margin-bottom: 0.375rem;
    font-weight: 500;
  }
  .operations :global(.check-field) {
    min-height: var(--control-height);
    font-weight: 400;
  }
  .wildcard-note {
    margin: 0;
    padding: 0.5rem 0.75rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface-subtle);
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
  }
  .wildcard-note code {
    color: var(--foreground);
    font-family: var(--font-mono);
  }
</style>
