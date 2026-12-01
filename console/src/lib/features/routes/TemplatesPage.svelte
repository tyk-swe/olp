<script lang="ts">
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import Callout from '#lib/components/Callout.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import ConfirmAction from '#lib/components/ConfirmAction.svelte';
  import ScrollTable from '#lib/components/ScrollTable.svelte';
  import { confirmDiscardChanges } from '#lib/editing/unsavedChanges.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { stateTitle } from '#lib/format.js';
  import { errorMessage } from '#lib/management/http.js';
  import { projectQueries } from '#lib/domain/projects/queries.js';
  import {
    listTemplates,
    getTemplate,
    deleteTemplate,
    applyTemplate,
    type RouteTemplate
  } from './api';
  import { routeKeys } from '#lib/domain/routes/routeKeys.js';
  import TemplateEditor from './TemplateEditor.svelte';
  import { fidelityLabel } from './routeFidelity.js';

  const access = useRole();
  const client = useQueryClient();
  const templates = createQuery(() => ({
    queryKey: routeKeys.templates(),
    queryFn: ({ signal }) => listTemplates(signal)
  }));
  const projects = createQuery(projectQueries.memberships);
  let selected = $state('');
  let editorVersion = $state(0);
  let editor = $state<ReturnType<typeof TemplateEditor>>();
  let results = $state<
    Awaited<ReturnType<typeof applyTemplate>>['results'] | null
  >(null);
  const detail = createQuery(() => ({
    queryKey: routeKeys.template(selected),
    queryFn: ({ signal }) => getTemplate(selected, signal),
    enabled: Boolean(selected)
  }));
  const current = $derived(detail.data ?? null);
  const placements = $derived(results ?? current?.routes ?? []);
  const canEdit = $derived(
    access.allows('PUT /api/v1/route-templates/{template_id}')
  );

  function select(id: string) {
    if (!confirmDiscardChanges(editor?.isDirty() ?? false)) return;
    selected = id;
    editorVersion += 1;
    results = null;
  }
  async function saved(value: RouteTemplate) {
    client.setQueryData(routeKeys.template(value.id), value);
    selected = value.id;
    await refresh();
  }
  async function refresh() {
    await client.invalidateQueries({ queryKey: routeKeys.templates() });
  }
</script>

<PageTitle title="Route templates" />
{#if access.allows('POST /api/v1/route-templates')}
  <div class="toolbar">
    <div class="page-actions">
      <button
        class="button button-secondary"
        type="button"
        onclick={() => select('')}
      >
        New template
      </button>
    </div>
  </div>
{/if}
<QueryView
  query={templates}
  loading="Loading templates…"
  emptyWhen={!templates.data?.length}
>
  {#snippet empty()}
    <EmptyState title="No route templates yet">
      Save a route as a template to reuse its targets and settings.
    </EmptyState>
  {/snippet}
  <ScrollTable label="Route templates">
    <table class="data-table">
      <caption class="sr-only">Route templates</caption>
      <thead>
        <tr>
          <th scope="col">Template</th>
          <th scope="col">Provider selector</th>
          <th scope="col">Model filter</th>
          <th scope="col">Actions</th>
        </tr>
      </thead>
      <tbody>
        {#each templates.data ?? [] as value (value.id)}
          <tr>
            <td><strong>{value.name}</strong></td>
            <td><code>{value.provider_selector}</code></td>
            <td><code>{value.model_filter}</code></td>
            <td>
              <div class="row-actions">
                <button
                  class="button button-secondary button-sm"
                  type="button"
                  onclick={() => select(value.id)}
                >
                  {canEdit ? 'Inspect and edit' : 'Inspect'}
                </button>
                {#if access.allows('POST /api/v1/route-templates/{template_id}/apply')}
                  {#key value.etag}
                    <ConfirmAction
                      small
                      label="Apply template"
                      description={value.auto_publish
                        ? 'Apply to matching certified models and publish generated routes immediately.'
                        : 'Apply to matching certified models and create route drafts.'}
                      identity={`${value.id}:${value.etag}`}
                      run={(requestId) => applyTemplate(value, requestId)}
                      refreshOnConflict={refresh}
                      done={async (result) => {
                        results = result.results;
                        await Promise.all([
                          refresh(),
                          client.invalidateQueries({
                            queryKey: routeKeys.lists
                          })
                        ]);
                      }}
                    />
                  {/key}
                {/if}
                {#if access.allows('DELETE /api/v1/route-templates/{template_id}')}
                  <ConfirmAction
                    small
                    danger
                    label="Delete template"
                    description={`Delete ${value.name}.`}
                    identity={`${value.id}:${value.etag}`}
                    run={() => deleteTemplate(value)}
                    done={async () => {
                      if (selected === value.id) selected = '';
                      await refresh();
                    }}
                  />
                {/if}
              </div>
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  </ScrollTable>
</QueryView>

{#if current && !canEdit}
  <section class="card stack-card" aria-labelledby="template-heading">
    <h2 id="template-heading">{current.name}</h2>
    <dl class="detail-list">
      <div>
        <dt>Project</dt>
        <dd>
          {current.project_id
            ? (projects.data?.find(({ id }) => id === current?.project_id)
                ?.name ?? current.project_id)
            : 'Installation'}
        </dd>
      </div>
      <div>
        <dt>Provider selector</dt>
        <dd><code>{current.provider_selector}</code></dd>
      </div>
      <div>
        <dt>Model filter</dt>
        <dd><code>{current.model_filter}</code></dd>
      </div>
      <div>
        <dt>Route slug pattern</dt>
        <dd><code>{current.slug_pattern}</code></dd>
      </div>
      <div>
        <dt>Timeout</dt>
        <dd>{current.overall_timeout_ms} ms</dd>
      </div>
      <div>
        <dt>Maximum attempts</dt>
        <dd>{current.max_attempts}</dd>
      </div>
      <div>
        <dt>Fidelity</dt>
        <dd>{fidelityLabel(current.fidelity)}</dd>
      </div>
      <div>
        <dt>Automatically publish</dt>
        <dd>{current.auto_publish ? 'Yes' : 'No'}</dd>
      </div>
      <div>
        <dt>Routing policy</dt>
        <dd>
          {#if current.routing_policy}
            <pre class="code-block">{JSON.stringify(
                current.routing_policy,
                null,
                2
              )}</pre>
          {:else}
            Inherit
          {/if}
        </dd>
      </div>
    </dl>
  </section>
{/if}

{#if current || results}
  <section class="section" aria-labelledby="placements-heading">
    <h2 id="placements-heading">Recorded placements</h2>
    {#if !placements.length}
      <div role="status">
        <EmptyState title="No matching certified models were placed" />
      </div>
    {:else}
      <ScrollTable label="Recorded placements">
        <table class="data-table">
          <caption class="sr-only">Template placements by model</caption>
          <thead>
            <tr>
              <th scope="col">Model</th>
              <th scope="col">Route</th>
              <th scope="col">Outcome</th>
              <th scope="col">Reason</th>
            </tr>
          </thead>
          <tbody>
            {#each placements as result (`${result.provider_model_id}:${result.route_slug}`)}
              <tr>
                <td>{result.upstream_model}</td>
                <td><code>{result.route_slug}</code></td>
                <td><span class="badge">{stateTitle(result.outcome)}</span></td>
                <td>{result.reason ?? ''}</td>
              </tr>
            {/each}
          </tbody>
        </table>
      </ScrollTable>
    {/if}
  </section>
{/if}

{#if selected && detail.isPending}
  <Skeleton label="Loading template…" rows={3} />
{:else if detail.isError}
  <div class="detail-error">
    <Callout tone="danger">
      {errorMessage(detail.error)}
      {#snippet actions()}
        <button
          class="button button-secondary button-sm"
          type="button"
          onclick={() => detail.refetch()}
        >
          Retry
        </button>
      {/snippet}
    </Callout>
  </div>
{/if}
{#if (!selected || current) && access.allows(current ? 'PUT /api/v1/route-templates/{template_id}' : 'POST /api/v1/route-templates')}
  {#key `${current?.id ?? 'new'}:${editorVersion}`}
    <TemplateEditor
      bind:this={editor}
      {current}
      reload={() => {
        editorVersion += 1;
      }}
      projects={projects.data ?? []}
      {saved}
    />
  {/key}
{/if}

<style>
  .row-actions {
    display: flex;
    gap: 0.5rem;
  }
  .detail-error {
    margin-top: 1.5rem;
  }
</style>
