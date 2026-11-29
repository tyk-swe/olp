<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import PageHeader from '#lib/components/PageHeader.svelte';
  import { goto } from '$app/navigation';
  import { resolve } from '$app/paths';
  import { page } from '$app/state';
  import { createQuery } from '@tanstack/svelte-query';
  import { errorMessage } from '#lib/management/http.js';
  import { projectQueries } from '#lib/domain/projects/queries.js';
  import { stateTitle } from '#lib/format.js';
  import {
    createInvestigation,
    type InvestigationEvidence,
    type InvestigationWrite
  } from './api';

  const initialProject = page.url.searchParams.get('project') ?? '';
  const initialRun = page.url.searchParams.get('run') ?? '';
  let evidence = $state<InvestigationEvidence[]>(
    initialRun ? [{ kind: 'run', id: initialRun }] : []
  );
  let evidenceKind = $state<InvestigationEvidence['kind']>('run');
  const evidenceKindLabels: Record<InvestigationEvidence['kind'], string> = {
    run: 'Run',
    step: 'Step',
    approval: 'Approval',
    span: 'Span',
    task: 'Task',
    delegation: 'Delegation'
  };
  let evidenceID = $state('');
  let evidenceError = $state('');
  const saveAction = useMutation();
  const projects = createQuery(projectQueries.memberships);
  let projectID = $state(initialProject);
  const validProject = $derived(
    projects.data?.some((project) => project.id === projectID) ?? false
  );

  function addEvidence() {
    if (!evidenceID.trim()) {
      evidenceError = 'Enter an evidence ID.';
      return;
    }
    if (evidence.length >= 100) {
      evidenceError = 'An investigation can include at most 100 references.';
      return;
    }
    evidence = [...evidence, { kind: evidenceKind, id: evidenceID.trim() }];
    evidenceID = '';
    evidenceError = '';
  }

  async function save(event: SubmitEvent) {
    event.preventDefault();
    if (!validProject) return;
    const form = new FormData(event.currentTarget as HTMLFormElement);
    const value = (name: string) => String(form.get(name) ?? '').trim();
    const from = value('from');
    const to = value('to');
    const runID = value('run_id');
    const minDuration = value('min_duration_ms');
    const maxDuration = value('max_duration_ms');
    const errorFilter = value('error');
    const tool = value('tool');
    const input: InvestigationWrite = {
      project_id: projectID,
      filters: {
        ...(from ? { from: new Date(from).toISOString() } : {}),
        ...(to ? { to: new Date(to).toISOString() } : {}),
        ...(runID ? { run_id: runID } : {}),
        ...(minDuration ? { min_duration_ms: Number(minDuration) } : {}),
        ...(maxDuration ? { max_duration_ms: Number(maxDuration) } : {}),
        ...(errorFilter ? { error: errorFilter === 'true' } : {}),
        ...(tool ? { tool } : {})
      },
      evidence,
      summary: value('summary')
    };
    await saveAction.submit(
      input,
      (submission, id) => createInvestigation(submission, id),
      async (saved) => {
        await goto(resolve(`investigations/${saved.id}`));
      }
    );
  }
</script>

<PageTitle title="New investigation" />
<PageHeader
  title="New investigation"
  description="Save filters, references and your summary. Source payloads are not saved."
  back={{ href: resolve('investigations'), label: 'All investigations' }}
/>
{#if projects.isError}
  <Callout tone="danger" title="Project memberships didn’t load">
    {errorMessage(projects.error)}
    {#snippet actions()}
      <button
        class="button button-secondary button-sm"
        type="button"
        onclick={() => projects.refetch()}
      >
        Retry memberships
      </button>
    {/snippet}
  </Callout>
{/if}
<form onsubmit={save}>
  <label class="form-field">
    Project
    <select name="project_id" required bind:value={projectID}>
      <option value="">Choose a project</option>
      {#each projects.data ?? [] as project (project.id)}
        <option value={project.id}>{project.name}</option>
      {/each}
    </select>
  </label>
  <fieldset>
    <legend>Filters</legend>
    <div class="form-grid">
      <label class="form-field">
        From <input type="datetime-local" name="from" />
      </label>
      <label class="form-field">
        To <input type="datetime-local" name="to" />
      </label>
      <label class="form-field">
        Run ID <input name="run_id" value={initialRun} />
      </label>
      <label class="form-field">
        Tool <input name="tool" maxlength="256" />
      </label>
      <label class="form-field">
        Minimum duration (ms) <input
          type="number"
          name="min_duration_ms"
          min="0"
          step="1"
        />
      </label>
      <label class="form-field">
        Maximum duration (ms) <input
          type="number"
          name="max_duration_ms"
          min="0"
          step="1"
        />
      </label>
      <label class="form-field">
        Error
        <select name="error">
          <option value="">Any</option>
          <option value="true">Error</option>
          <option value="false">No error</option>
        </select>
      </label>
    </div>
  </fieldset>
  <fieldset>
    <legend>Evidence references ({evidence.length} of 100)</legend>
    <p class="section-help">
      References must belong to the chosen project. Source evidence may expire
      independently.
    </p>
    {#if evidence.length}
      <ul>
        {#each evidence as item, index (index)}
          <li>
            <span>{stateTitle(item.kind)} <code>{item.id}</code></span>
            <button
              class="button button-quiet button-sm"
              type="button"
              aria-label={`Remove ${item.kind} ${item.id}`}
              onclick={() =>
                (evidence = evidence.filter((_, i) => i !== index))}
            >
              Remove
            </button>
          </li>
        {/each}
      </ul>
    {/if}
    <div class="add-evidence">
      <label class="form-field">
        Evidence kind
        <select bind:value={evidenceKind}>
          {#each Object.entries(evidenceKindLabels) as [value, label] (value)}
            <option {value}>{label}</option>
          {/each}
        </select>
      </label>
      <label class="form-field">
        Evidence ID <input bind:value={evidenceID} />
      </label>
      <button
        class="button button-secondary"
        type="button"
        onclick={addEvidence}
      >
        Add evidence
      </button>
    </div>
    {#if evidenceError}<p class="inline-problem" role="alert">
        {evidenceError}
      </p>{/if}
  </fieldset>
  <label class="form-field">
    Summary <textarea name="summary" required maxlength="4096" rows="5"
    ></textarea>
  </label>
  <div class="form-actions is-sticky">
    {#if saveAction.error}
      <p class="inline-problem" role="alert">{saveAction.error}</p>
    {/if}
    <button
      class="button button-primary"
      type="submit"
      disabled={saveAction.busy || !validProject}
      aria-busy={saveAction.busy}
    >
      {saveAction.busy ? 'Saving…' : 'Save investigation'}
    </button>
  </div>
</form>

<style>
  form {
    display: grid;
    gap: var(--space);
    max-width: 60rem;
  }

  fieldset {
    display: grid;
    min-width: 0;
    gap: var(--space);
    margin: 0;
    padding: var(--pad-card);
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
  }

  legend {
    padding-inline: 0.375rem;
    font-weight: 600;
  }

  ul {
    display: grid;
    gap: 0.375rem;
  }

  li {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
  }

  .add-evidence {
    display: flex;
    flex-wrap: wrap;
    align-items: end;
    gap: var(--space);
  }

  .add-evidence > label {
    flex: 1 1 14rem;
  }

  .form-actions .inline-problem {
    width: 100%;
  }

  code {
    overflow-wrap: anywhere;
  }
</style>
