<script lang="ts">
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import { resolve } from '$app/paths';
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import Tabs from '#lib/components/Tabs.svelte';
  import { routeTabs } from '#lib/features/routes/routeTabs.js';
  import RouteFidelityEditor from './RouteFidelityEditor.svelte';
  import RouteToolExecutionEditor from './RouteToolExecutionEditor.svelte';
  import RoutePassthroughEditor from './RoutePassthroughEditor.svelte';
  import RoutingPolicyEditor from '#lib/features/routes/routing/RoutingPolicyEditor.svelte';
  import { focusErrorSummary, focusFormError } from '#lib/editing/focusError.js';
  import RouteTargets from './RouteTargets.svelte';
  import RouteResilienceEditor from './RouteResilienceEditor.svelte';
  import RouteCacheEditor from '#lib/features/routes/cache/RouteCacheEditor.svelte';
  import RoutePublishPanel from './RoutePublishPanel.svelte';
  import RouteSimulation from './RouteSimulation.svelte';
  import RouteFixtureChecks from './RouteFixtureChecks.svelte';
  import { errorMessage } from '#lib/management/http.js';
  import ConflictNotice from '#lib/components/ConflictNotice.svelte';
  import ReadOnlyNote from '#lib/components/ReadOnlyNote.svelte';
  import { formatDate } from '#lib/format.js';
  import { RouteDraftEditorState } from './routeDraftEditor.svelte.js';
  import ProjectScopeField from '#lib/domain/projects/ProjectScopeField.svelte';
  let { draftId }: { draftId?: string } = $props();
  const editor = new RouteDraftEditorState(() => draftId);
</script>

<PageTitle title="Routes" />

<PageHeader
  title={editor.isNew ? 'New route' : (editor.draft.data?.slug ?? 'Route draft')}
  description={editor.draft.data
    ? `Draft started ${formatDate(editor.draft.data.created_at)} by ${editor.draft.data.created_by_email ?? 'a removed account'}${editor.draft.data.based_on_revision_id ? `, based on revision ${editor.draft.data.based_on_revision_id}` : ''}`
    : 'Pick which models can serve this route and what happens when one fails.'}
  back={{ href: resolve('routes'), label: 'All routes' }}
>
  {#snippet actions()}
    {#if editor.canManage && editor.resourceId && editor.draft.data}
      {@const draft = editor.draft.data}
      <Button variant="danger" onclick={() => editor.remove(draft)} disabled={Boolean(editor.busy)}>
        Delete draft
      </Button>
    {/if}
  {/snippet}
</PageHeader>
{#if editor.draft.data?.route_id}
  <Tabs label="Route" tabs={routeTabs(editor.draft.data.id, editor.draft.data.route_id)} />
{/if}
{#if !editor.canManage}<ReadOnlyNote>
    Your role can view this route draft but not change or activate it.
  </ReadOnlyNote>{/if}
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
{#if !editor.isNew && editor.draft.isError && !editor.draft.data}
  <div class="load-error">
    <QueryError query={editor.draft} message={errorMessage(editor.draft.error)} />
  </div>
{/if}
{#if !editor.isNew && editor.draft.isPending}
  <Skeleton label="Loading route editor…" rows={8} />
{:else if editor.isNew || editor.draft.data}
  <form
    novalidate
    class="studio-form"
    aria-busy={Boolean(editor.busy)}
    onsubmit={async (event) => {
      event.preventDefault();
      const root = event.currentTarget.closest('main');
      if (editor.isNew) await editor.create();
      else if (editor.draft.data) await editor.save(editor.draft.data);
      if (root) await focusFormError(root);
    }}
  >
    <div class="studio">
      <div class="studio-main stack">
        <fieldset class="stack" disabled={editor.isNew && editor.busy === 'save'}>
          <section class="card stack-card" aria-labelledby="route-contract-heading">
            <h2 id="route-contract-heading">Slug and operations</h2>
            <div class="form-grid">
              <InputField
                label="Public model slug"
                hint="Clients send this value as their model. Direct provider/model addressing is unavailable."
                full
                autocomplete="off"
                error={editor.fieldErrors.slug}
                bind:value={editor.slug}
                oninput={editor.touch}
                disabled={!editor.canManage}
              />
              {#if editor.isNew}<ProjectScopeField
                  id="route-project"
                  bind:value={editor.projectId}
                  disabled={!editor.canManage || Boolean(editor.busy)}
                />{:else if editor.draft.data}<div class="form-field">
                  <span class="muted">Project</span><span>
                    {editor.draft.data.project_name ?? 'Installation-wide'}
                  </span>
                </div>{/if}
              <fieldset class="form-field full operations">
                <legend> Supported operations </legend>{#each editor.operationOptions as option (option[0])}<CheckField
                    label={option[1]}
                    checked={editor.operations.includes(option[0])}
                    disabled={!editor.canManage}
                    onchange={(event) => editor.toggleOperation(option[0], event.currentTarget.checked)}
                  />{/each}
              </fieldset>
            </div>
          </section>

          <RouteFidelityEditor {editor} />
          <RouteToolExecutionEditor {editor} />
          <RoutePassthroughEditor {editor} />
          <RouteTargets {editor} />

          <section class="card stack-card" aria-labelledby="advanced-heading">
            <h2 id="advanced-heading">Deadline and failover</h2>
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
                label="Maximum attempts"
                type="number"
                min="1"
                max="32767"
                error={editor.fieldErrors.maxAttempts}
                bind:value={editor.maxAttempts}
                oninput={editor.touch}
                disabled={!editor.canManage}
              />
            </div>
            <Advanced label="When OLP tries another target">
              <p class="section-help">
                OLP tries another target only before any response bytes are sent, after a connection or transport
                failure, a configured timeout, or an HTTP 401, 429 or 5xx response. It uses only the retries and
                fallback routes in this draft, with no hidden SDK retries, hedges or retries after bytes reach the
                client, and weighted rendezvous ordering is deterministic inside each priority group.
              </p>
            </Advanced>
          </section>
          <RouteResilienceEditor {editor} />
        </fieldset>
        <RouteCacheEditor {editor} />
      </div>
      <RoutePublishPanel {editor} />
    </div>
    {#if editor.canManage}
      <div class="form-actions is-sticky">
        <Button
          type="submit"
          variant={editor.isNew ? 'primary' : 'secondary'}
          busy={editor.busy === 'save'}
          disabled={Boolean(editor.busy)}
        >
          {editor.busy === 'save' ? 'Saving…' : editor.isNew ? 'Create draft' : 'Save draft'}
        </Button>
      </div>
    {/if}
  </form>
  <RouteSimulation {editor} />
  {#if editor.draft.data}
    {#key `${editor.draft.data.id}:${editor.draft.data.etag}`}
      <RouteFixtureChecks
        draftId={editor.draft.data.id}
        draftEtag={editor.draft.data.etag}
        disabled={editor.publicationBlocked || editor.hasUnsavedChanges}
      />
    {/key}
  {/if}
{/if}

{#if editor.draft.data}<RoutingPolicyEditor
    bind:this={editor.policyEditor}
    scope="route-draft"
    id={editor.draft.data.id}
    resourceEtag={editor.draft.data.etag}
    canManage={editor.canManage && !editor.busy}
    bind:dirty={editor.policyDirty}
    bind:busy={editor.policyBusy}
    onSaved={editor.policySaved}
  />{/if}

<style>
  .load-error {
    margin-top: 1rem;
  }
  .studio-form {
    margin-top: 1.5rem;
  }
  .studio {
    display: grid;
    grid-template-columns: minmax(0, 1fr) 19rem;
    gap: var(--space);
    align-items: start;
  }
  .studio-main {
    min-width: 0;
  }
  .studio-main > :global(.stack-card),
  .studio-main > fieldset > :global(.stack-card) {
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
  @media (max-width: 64rem) {
    .studio {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
