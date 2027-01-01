<script lang="ts">
  import { untrack } from 'svelte';
  import Button from '#lib/components/Button.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import { staticOptions } from '#lib/components/entityOptions.js';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { listPromptShares, type PromptShare } from '#lib/domain/publications/api.js';
  import { useAction, useMutation } from '#lib/editing/action.svelte.js';
  import { formProblem } from '#lib/editing/validation.js';
  import { createPromptShare, deletePromptShare, type Publication } from './publicationApi.js';

  let {
    publication,
    projects,
    organizations,
    onClose
  }: {
    publication: Publication;
    projects: readonly { id: string; name: string }[];
    organizations: readonly { id: string; name: string }[];
    onClose: () => void;
  } = $props();

  const loadAction = useAction();
  const mutation = useMutation();
  let shares = $state<PromptShare[]>([]);
  let targetKind = $state<'project' | 'organization'>('project');
  let targetId = $state('');
  let reloadToken = $state(0);

  $effect(() => {
    const id = publication.id;
    void reloadToken;
    untrack(
      () =>
        void loadAction.run(
          (signal) => listPromptShares(id, signal),
          (items) => {
            shares = items;
          },
          { fallback: 'Could not load prompt share grants.' }
        )
    );
    return () => loadAction.cancel();
  });

  const projectSource = staticOptions(() =>
    projects
      .filter((project) => project.id !== publication.project_id)
      .map((project) => ({ value: project.id, label: project.name }))
  );

  const orgSource = staticOptions(() => organizations.map((org) => ({ value: org.id, label: org.name })));

  const targetSource = $derived(targetKind === 'project' ? projectSource : orgSource);
  const error = $derived(mutation.error || loadAction.error);

  async function grantShare(event: SubmitEvent) {
    event.preventDefault();
    if (mutation.busy) return;
    if (!targetId) {
      mutation.check(formProblem(`Choose a target ${targetKind}.`));
      return;
    }
    const input = targetKind === 'project' ? { target_project_id: targetId } : { target_organization_id: targetId };
    await mutation.submit(
      input,
      (submission, requestId) => createPromptShare(publication.id, submission, requestId),
      () => {
        targetId = '';
        notify('Read-only share grant added.');
        reloadToken += 1;
      },
      { key: 'grant' }
    );
  }

  async function revokeShare(share: PromptShare) {
    if (mutation.busy) return;
    await mutation.submit(
      share,
      (submission, requestId) => deletePromptShare(publication.id, submission.id, requestId),
      () => {
        notify('Share grant revoked.');
        reloadToken += 1;
      },
      { key: `revoke:${share.id}` }
    );
  }
</script>

<FormDialog
  title="Share prompt"
  description={`Grant read-only access to ${publication.name} for other projects or organizations. Recipients can inspect revisions and fork into their own projects.`}
  busy={mutation.busy}
  dirty={Boolean(targetId)}
  {onClose}
>
  {#snippet children(close)}
    <div class="stack">
      <FormErrorSummary message={error} />

      <form class="stack" novalidate onsubmit={grantShare}>
        <SelectField
          label="Share with"
          bind:value={targetKind}
          onchange={() => (targetId = '')}
          options={[
            { value: 'project', label: 'Project' },
            { value: 'organization', label: 'Organization' }
          ]}
        />
        <FormField label={targetKind === 'project' ? 'Target project' : 'Target organization'} required>
          {#snippet control(attributes)}
            {#key targetKind}
              <EntityPicker
                {...attributes}
                source={targetSource}
                emptyLabel={targetKind === 'project' ? 'Choose a project' : 'Choose an organization'}
                bind:value={targetId}
              />
            {/key}
          {/snippet}
        </FormField>
        <div class="form-actions">
          <Button variant="primary" type="submit" disabled={mutation.busy} busy={mutation.key === 'grant'}>
            Grant read-only share
          </Button>
          <Button variant="quiet" disabled={mutation.busy} onclick={close}>Done</Button>
        </div>
      </form>

      <section class="stack" aria-label="Active share grants">
        <h4>Active share grants</h4>
        {#if loadAction.busy && shares.length === 0}
          <Skeleton label="Loading share grants" />
        {:else if shares.length === 0}
          <p class="section-help">This prompt is not shared outside its owning project.</p>
        {:else}
          <ul class="share-list">
            {#each shares as share (share.id)}
              <li class="share-item">
                <div class="share-target">
                  <StatusBadge
                    label={share.target_organization_id ? 'Organization' : 'Project'}
                    tone={share.target_organization_id ? 'accent' : 'neutral'}
                  />
                  <span>{share.target_name || share.target_project_id || share.target_organization_id}</span>
                </div>
                <Button
                  small
                  variant="danger"
                  disabled={mutation.busy}
                  busy={mutation.key === `revoke:${share.id}`}
                  srContext={share.target_name || share.id}
                  onclick={() => revokeShare(share)}
                >
                  Revoke
                </Button>
              </li>
            {/each}
          </ul>
        {/if}
      </section>
    </div>
  {/snippet}
</FormDialog>

<style>
  .share-list {
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-direction: column;
    gap: 0.5rem;
  }
  .share-item {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    padding: 0.5rem 0.625rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-item);
    background: var(--surface-subtle);
  }
  .share-target {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    min-width: 0;
  }
</style>
