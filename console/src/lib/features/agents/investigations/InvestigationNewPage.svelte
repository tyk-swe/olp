<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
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
  import { projectQueries } from '#lib/domain/projects/queries.js';
  import { stateTitle } from '#lib/format.js';
  import { createInvestigation, type InvestigationEvidence } from './investigationApi.js';
  import {
    investigationServerFields,
    validateInvestigationDraft,
    type InvestigationField
  } from './investigationDraft.js';

  const initialProject = page.url.searchParams.get('project') ?? '';
  const initialRun = page.url.searchParams.get('run') ?? '';
  let evidence = $state<InvestigationEvidence[]>(initialRun ? [{ kind: 'run', id: initialRun }] : []);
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
  const writableProjects = $derived((projects.data ?? []).filter((project) => project.role === 'manager'));
  const validProject = $derived(writableProjects.some((project) => project.id === projectID));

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
      saveAction.check(formProblem('Finish or clear the date and time fields.'));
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
<QueryError query={projects} title="Project memberships didn’t load" retryLabel="Retry memberships" />
<form novalidate onsubmit={save}>
  <SelectField
    label="Project"
    error={saveAction.fieldErrors.projectId}
    name="project_id"
    placeholder="Choose a project"
    options={writableProjects.map((project) => ({ value: project.id, label: project.name }))}
    required
    bind:value={projectID}
  />
  <fieldset>
    <legend>Filters</legend>
    <div class="form-grid">
      <InputField
        label="From"
        error={saveAction.fieldErrors.from}
        type="datetime-local"
        value={undefined}
        name="from"
      />
      <InputField label="To" error={saveAction.fieldErrors.to} type="datetime-local" value={undefined} name="to" />
      <InputField label="Run ID" name="run_id" value={initialRun} />
      <InputField label="Tool" name="tool" value={undefined} maxlength={256} />
      <InputField
        label="Minimum duration (ms)"
        error={saveAction.fieldErrors.minDuration}
        type="number"
        value={undefined}
        name="min_duration_ms"
        min="0"
        step="1"
      />
      <InputField
        label="Maximum duration (ms)"
        error={saveAction.fieldErrors.maxDuration}
        type="number"
        value={undefined}
        name="max_duration_ms"
        min="0"
        step="1"
      />
      <SelectField
        label="Error"
        value={undefined}
        name="error"
        placeholder="Any"
        options={[
          { value: 'true', label: 'Error' },
          { value: 'false', label: 'No error' }
        ]}
      />
    </div>
  </fieldset>
  <fieldset>
    <legend>Evidence references ({evidence.length} of 100)</legend>
    <p class="section-help">References must belong to the chosen project. Source evidence may expire independently.</p>
    {#if evidence.length}
      <ul>
        {#each evidence as item, index (index)}
          <li>
            <span>{stateTitle(item.kind)} <code>{item.id}</code></span>
            <Button
              variant="quiet"
              small
              aria-label={`Remove ${item.kind} ${item.id}`}
              onclick={() => (evidence = evidence.filter((_, i) => i !== index))}
            >
              Remove
            </Button>
          </li>
        {/each}
      </ul>
    {/if}
    <div class="add-evidence">
      <SelectField label="Evidence kind" options={evidenceKindLabels} bind:value={evidenceKind} />
      <InputField label="Evidence ID" bind:value={evidenceID} />
      <Button onclick={addEvidence}>Add evidence</Button>
    </div>
    {#if evidenceError}<p class="inline-problem" role="alert">
        {evidenceError}
      </p>{/if}
  </fieldset>
  <TextareaField
    label="Summary"
    error={saveAction.fieldErrors.summary}
    value={undefined}
    name="summary"
    required
    maxlength={4096}
    rows={5}
  />
  <FormErrorSummary message={saveAction.error} />
  <FormActions sticky submit="Save investigation" busyLabel="Saving…" busy={saveAction.busy} disabled={!validProject} />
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

  .add-evidence > :global(.form-field) {
    flex: 1 1 14rem;
  }

  .add-evidence > :global(.form-field) {
    flex: 1 1 14rem;
  }

  code {
    overflow-wrap: anywhere;
  }
</style>
