<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { holdsIncompleteDateTime } from '#lib/editing/dateInput.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { formProblem } from '#lib/editing/validation.js';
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
    type InvestigationEvidence
  } from './investigationApi';
  import {
    investigationServerFields,
    validateInvestigationDraft,
    type InvestigationField
  } from './investigationDraft';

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
  const saveAction = useMutation<InvestigationField>();
  const projects = createQuery(projectQueries.memberships);
  let projectID = $state(initialProject);
  const writableProjects = $derived(
    (projects.data ?? []).filter((project) => project.role === 'manager')
  );
  const validProject = $derived(
    writableProjects.some((project) => project.id === projectID)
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

  async function save(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    if (saveAction.busy) return;
    if (holdsIncompleteDateTime(form)) {
      saveAction.check(
        formProblem('Finish or clear the date and time fields.')
      );
      await focusFormError(form);
      return;
    }
    const data = new FormData(form);
    const value = (name: string) => String(data.get(name) ?? '');
    const checked = validateInvestigationDraft({
      projectId: projectID,
      validProject,
      from: value('from'),
      to: value('to'),
      runId: value('run_id'),
      tool: value('tool'),
      minDuration: value('min_duration_ms'),
      maxDuration: value('max_duration_ms'),
      errorFilter: value('error').trim(),
      summary: value('summary'),
      evidence
    });
    if (!saveAction.check(checked)) {
      await focusFormError(form);
      return;
    }
    const accepted = await saveAction.submit(
      checked.value,
      (submission, id) => createInvestigation(submission, id),
      async (saved) => {
        await goto(resolve(`investigations/${saved.id}`));
      },
      { serverFields: investigationServerFields }
    );
    if (!accepted) await focusFormError(form);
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
<form novalidate onsubmit={save}>
  <FormField label="Project" error={saveAction.fieldErrors.projectId}>
    {#snippet control(attributes)}
      <select {...attributes} name="project_id" required bind:value={projectID}>
        <option value="">Choose a project</option>
        {#each writableProjects as project (project.id)}
          <option value={project.id}>{project.name}</option>
        {/each}
      </select>
    {/snippet}
  </FormField>
  <fieldset>
    <legend>Filters</legend>
    <div class="form-grid">
      <FormField label="From" error={saveAction.fieldErrors.from}>
        {#snippet control(attributes)}
          <input {...attributes} type="datetime-local" name="from" />
        {/snippet}
      </FormField>
      <FormField label="To" error={saveAction.fieldErrors.to}>
        {#snippet control(attributes)}
          <input {...attributes} type="datetime-local" name="to" />
        {/snippet}
      </FormField>
      <label class="form-field">
        Run ID <input name="run_id" value={initialRun} />
      </label>
      <label class="form-field">
        Tool <input name="tool" maxlength="256" />
      </label>
      <FormField
        label="Minimum duration (ms)"
        error={saveAction.fieldErrors.minDuration}
      >
        {#snippet control(attributes)}
          <input
            {...attributes}
            type="number"
            name="min_duration_ms"
            min="0"
            step="1"
          />
        {/snippet}
      </FormField>
      <FormField
        label="Maximum duration (ms)"
        error={saveAction.fieldErrors.maxDuration}
      >
        {#snippet control(attributes)}
          <input
            {...attributes}
            type="number"
            name="max_duration_ms"
            min="0"
            step="1"
          />
        {/snippet}
      </FormField>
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
  <FormField label="Summary" error={saveAction.fieldErrors.summary}>
    {#snippet control(attributes)}
      <textarea
        {...attributes}
        name="summary"
        required
        maxlength="4096"
        rows="5"></textarea>
    {/snippet}
  </FormField>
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
