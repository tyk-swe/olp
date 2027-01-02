<script lang="ts">
  import { tick } from 'svelte';
  import Button from '#lib/components/Button.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import { staticOptions } from '#lib/components/entityOptions.js';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import type { PromptCollection } from '#lib/domain/publications/api.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { formProblem } from '#lib/editing/validation.js';
  import { forkPrompt, type Publication } from './publicationApi.js';

  let {
    publication,
    revisionId = '',
    managedProjects,
    collections,
    onForked,
    onClose
  }: {
    publication: Publication;
    revisionId?: string;
    managedProjects: readonly { id: string; name: string }[];
    collections: readonly PromptCollection[];
    onForked: (forked: Publication) => Promise<void> | void;
    onClose: () => void;
  } = $props();

  const mutation = useMutation();
  let targetProjectId = $state('');
  let targetCollectionId = $state('');
  let forkName = $state('');
  let defaultName = $state('');
  let forked: Publication | null = $state(null);
  let initialized = false;

  $effect.pre(() => {
    if (!initialized) {
      initialized = true;
      targetProjectId = managedProjects[0]?.id ?? '';
      defaultName = `${publication.name} (fork)`;
      forkName = defaultName;
    }
  });

  $effect.pre(() => {
    if (!targetProjectId && managedProjects[0]) {
      targetProjectId = managedProjects[0].id;
    }
  });

  const projectSource = staticOptions(() =>
    managedProjects.map((project) => ({ value: project.id, label: project.name }))
  );

  const collectionSource = staticOptions(() =>
    collections
      .filter((item) => item.project_id === targetProjectId)
      .map((item) => ({ value: item.id, label: item.name }))
  );

  async function submitFork(event: SubmitEvent, close: () => void) {
    event.preventDefault();
    if (mutation.busy) return;
    if (!targetProjectId) {
      mutation.check(formProblem('Choose a target project.'));
      return;
    }
    const trimmedName = forkName.trim();
    if (!trimmedName) {
      mutation.check(formProblem('Enter a name for the forked prompt.'));
      return;
    }
    const input = {
      project_id: targetProjectId,
      name: trimmedName,
      collection_id: targetCollectionId || null,
      ...(revisionId ? { revision_id: revisionId } : {})
    };
    const accepted = await mutation.submit(
      input,
      (submission, requestId) => forkPrompt(publication.id, submission, requestId),
      (created) => {
        forked = created;
        notify(`Forked ${publication.name} into ${created.name}.`);
      },
      { key: 'fork' }
    );
    const created = forked;
    if (accepted && created) {
      await tick();
      close();
      await onForked(created);
    }
  }
</script>

<FormDialog
  title="Fork prompt"
  description={`Create an independent editable draft copy of ${publication.name} in a project you manage.`}
  busy={mutation.busy}
  dirty={!forked &&
    (forkName !== defaultName || targetProjectId !== (managedProjects[0]?.id ?? '') || Boolean(targetCollectionId))}
  requiredLegend
  {onClose}
>
  {#snippet children(close)}
    <form class="stack" novalidate onsubmit={(event) => submitFork(event, close)}>
      <FormErrorSummary message={mutation.error} />
      <FormField label="Target project" required>
        {#snippet control(attributes)}
          <EntityPicker
            {...attributes}
            source={projectSource}
            emptyLabel="Choose a project"
            bind:value={targetProjectId}
            onchange={() => (targetCollectionId = '')}
          />
        {/snippet}
      </FormField>
      <InputField label="Prompt name" required bind:value={forkName} />
      <FormField label="Target collection">
        {#snippet control(attributes)}
          <EntityPicker
            {...attributes}
            source={collectionSource}
            emptyLabel="Uncategorized"
            bind:value={targetCollectionId}
          />
        {/snippet}
      </FormField>
      {#if revisionId}
        <p class="section-help">Forking source revision <code>{revisionId}</code>.</p>
      {/if}
      <div class="form-actions">
        <Button variant="primary" type="submit" disabled={mutation.busy} busy={mutation.busy}>Fork prompt</Button>
        <Button variant="quiet" disabled={mutation.busy} onclick={close}>Cancel</Button>
      </div>
    </form>
  {/snippet}
</FormDialog>
