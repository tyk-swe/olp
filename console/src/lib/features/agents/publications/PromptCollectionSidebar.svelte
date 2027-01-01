<script lang="ts">
  import { tick } from 'svelte';
  import Button from '#lib/components/Button.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import { staticOptions } from '#lib/components/entityOptions.js';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import type { PromptCollection, PromptScope } from '#lib/domain/publications/api.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { formProblem } from '#lib/editing/validation.js';
  import { createPromptCollection, deletePromptCollection, updatePromptCollection } from './publicationApi.js';

  type TreeNode = { collection: PromptCollection; depth: number; children: TreeNode[] };

  let {
    collections,
    projects,
    managedProjectIds,
    canManage,
    selectedScope,
    selectedCollectionId,
    onSelectAll,
    onSelectShared,
    onSelectCollection,
    onChanged
  }: {
    collections: readonly PromptCollection[];
    projects: readonly { id: string; name: string }[];
    managedProjectIds: readonly string[];
    canManage: boolean;
    selectedScope: PromptScope;
    selectedCollectionId: string;
    onSelectAll: () => void;
    onSelectShared: () => void;
    onSelectCollection: (collectionId: string) => void;
    onChanged: (deletedId?: string) => Promise<void> | void;
  } = $props();

  const mutation = useMutation();
  let dialogOpen = $state(false);
  let editing = $state<PromptCollection | null>(null);
  let formProjectId = $state('');
  let formParentId = $state('');
  let formName = $state('');
  let formDescription = $state('');
  let saved = $state(false);

  const managedProjects = $derived(projects.filter((project) => managedProjectIds.includes(project.id)));
  const projectSource = staticOptions(() =>
    managedProjects.map((project) => ({ value: project.id, label: project.name }))
  );

  const depthById = $derived.by(() => {
    const byId: Record<string, PromptCollection> = {};
    for (const item of collections) {
      byId[item.id] = item;
    }
    const depths: Record<string, number> = {};
    const compute = (id: string, seen: Record<string, boolean>): number => {
      if (depths[id] !== undefined) return depths[id];
      const item = byId[id];
      if (!item || !item.parent_id || !byId[item.parent_id] || seen[item.parent_id]) {
        depths[id] = 1;
        return 1;
      }
      seen[id] = true;
      depths[id] = 1 + compute(item.parent_id, seen);
      return depths[id];
    };
    for (const item of collections) {
      compute(item.id, {});
    }
    return depths;
  });

  const tree = $derived.by(() => {
    const nodes: Record<string, TreeNode> = {};
    for (const item of collections) {
      nodes[item.id] = { collection: item, depth: depthById[item.id] ?? 1, children: [] };
    }
    const roots: TreeNode[] = [];
    for (const item of collections) {
      const node = nodes[item.id];
      if (item.parent_id && nodes[item.parent_id]) {
        nodes[item.parent_id].children.push(node);
      } else {
        roots.push(node);
      }
    }
    const sortNodes = (list: TreeNode[]) => {
      list.sort((a, b) => a.collection.name.localeCompare(b.collection.name));
      for (const item of list) sortNodes(item.children);
    };
    sortNodes(roots);
    return roots;
  });

  const flatNodes = $derived.by(() => {
    const out: TreeNode[] = [];
    const walk = (list: TreeNode[]) => {
      for (const node of list) {
        out.push(node);
        walk(node.children);
      }
    };
    walk(tree);
    return out;
  });

  const descendantIds = $derived.by(() => {
    if (!editing) return {} as Record<string, boolean>;
    const blocked: Record<string, boolean> = { [editing.id]: true };
    let added = true;
    while (added) {
      added = false;
      for (const item of collections) {
        if (item.parent_id && blocked[item.parent_id] && !blocked[item.id]) {
          blocked[item.id] = true;
          added = true;
        }
      }
    }
    return blocked;
  });

  const parentSource = staticOptions(() =>
    collections
      .filter((item) => item.project_id === formProjectId && !descendantIds[item.id] && (depthById[item.id] ?? 1) < 3)
      .map((item) => ({ value: item.id, label: item.name }))
  );

  const isDirty = $derived(
    !saved &&
      (editing
        ? formName.trim() !== editing.name ||
          formDescription.trim() !== (editing.description ?? '') ||
          formParentId !== (editing.parent_id ?? '')
        : Boolean(formName.trim() || formDescription.trim() || formParentId))
  );

  function openCreate() {
    mutation.reset();
    saved = false;
    editing = null;
    formProjectId = managedProjects[0]?.id ?? '';
    formParentId = '';
    formName = '';
    formDescription = '';
    dialogOpen = true;
  }

  function openEdit(item: PromptCollection) {
    mutation.reset();
    saved = false;
    editing = item;
    formProjectId = item.project_id;
    formParentId = item.parent_id ?? '';
    formName = item.name;
    formDescription = item.description ?? '';
    dialogOpen = true;
  }

  async function saveCollection(event: SubmitEvent, close: () => void) {
    event.preventDefault();
    if (mutation.busy) return;
    const trimmedName = formName.trim();
    if (!trimmedName) {
      mutation.check(formProblem('Enter a collection name.'));
      return;
    }
    if (!formProjectId) {
      mutation.check(formProblem('Choose a project for this collection.'));
      return;
    }
    const target = editing;
    const input = {
      project_id: formProjectId,
      name: trimmedName,
      parent_id: formParentId || null,
      description: formDescription.trim()
    };
    const ok = await mutation.submit(
      { target, input },
      (submission, requestId) =>
        submission.target
          ? updatePromptCollection(submission.target, submission.input, requestId)
          : createPromptCollection(submission.input, requestId),
      () => {
        saved = true;
        notify(target ? 'Collection updated.' : 'Collection created.');
      },
      { key: target ? `update:${target.id}` : 'create' }
    );
    if (ok) {
      await tick();
      close();
      await onChanged();
    }
  }

  async function removeCollection(item: PromptCollection) {
    if (mutation.busy) return;
    const confirmed = await confirmAction({
      title: `Delete collection ${item.name}?`,
      body: 'Prompts in this collection will remain in the library as uncategorized.',
      confirmLabel: 'Delete collection',
      danger: true
    });
    if (!confirmed) return;
    await mutation.submit(
      item,
      (submission, requestId) => deletePromptCollection(submission, requestId),
      async () => {
        notify(`Deleted collection ${item.name}.`);
        await onChanged(item.id);
      },
      { key: `delete:${item.id}` }
    );
  }

  function projectName(projectId: string) {
    return projects.find((project) => project.id === projectId)?.name ?? '';
  }
</script>

<aside class="collection-sidebar card" aria-label="Prompt collections">
  <div class="sidebar-header">
    <h3>Library</h3>
    {#if canManage && managedProjects.length > 0}
      <Button small disabled={mutation.busy} busy={mutation.key === 'create'} onclick={openCreate}>
        New collection
      </Button>
    {/if}
  </div>

  <nav class="sidebar-nav" aria-label="Prompt filters">
    <button
      type="button"
      class="sidebar-item"
      class:is-active={selectedScope === 'all' && !selectedCollectionId}
      aria-current={selectedScope === 'all' && !selectedCollectionId ? 'page' : undefined}
      onclick={onSelectAll}
    >
      All prompts
    </button>
    <button
      type="button"
      class="sidebar-item"
      class:is-active={selectedScope === 'shared'}
      aria-current={selectedScope === 'shared' ? 'page' : undefined}
      onclick={onSelectShared}
    >
      Shared with me
    </button>
  </nav>

  <div class="sidebar-section">
    <h4>Collections</h4>
    {#if flatNodes.length === 0}
      <p class="sidebar-empty">No collections yet.</p>
    {:else}
      <ul class="collection-list">
        {#each flatNodes as node (node.collection.id)}
          {@const item = node.collection}
          {@const canEditItem = canManage && managedProjectIds.includes(item.project_id)}
          <li class="collection-row" style:padding-left="{(node.depth - 1) * 0.875}rem">
            <button
              type="button"
              class="sidebar-item collection-button"
              class:is-active={selectedCollectionId === item.id}
              aria-current={selectedCollectionId === item.id ? 'page' : undefined}
              onclick={() => onSelectCollection(item.id)}
            >
              <span class="collection-name">{item.name}</span>
              {#if projects.length > 1 && projectName(item.project_id)}
                <small class="collection-project">{projectName(item.project_id)}</small>
              {/if}
            </button>
            {#if canEditItem}
              <div class="collection-actions">
                <Button
                  small
                  variant="quiet"
                  disabled={mutation.busy}
                  busy={mutation.key === `update:${item.id}`}
                  srContext={item.name}
                  onclick={() => openEdit(item)}
                >
                  Edit
                </Button>
                <Button
                  small
                  variant="quiet"
                  disabled={mutation.busy}
                  busy={mutation.key === `delete:${item.id}`}
                  srContext={item.name}
                  onclick={() => removeCollection(item)}
                >
                  Delete
                </Button>
              </div>
            {/if}
          </li>
        {/each}
      </ul>
    {/if}
  </div>
</aside>

{#if dialogOpen}
  <FormDialog
    title={editing ? 'Edit collection' : 'New collection'}
    description="Organize prompts into folders within a project, nested up to three levels deep."
    busy={mutation.busy}
    dirty={isDirty}
    requiredLegend
    onClose={() => (dialogOpen = false)}
  >
    {#snippet children(close)}
      <form class="stack" novalidate onsubmit={(event) => saveCollection(event, close)}>
        <FormErrorSummary message={mutation.error} />
        <InputField label="Name" required bind:value={formName} />
        <FormField label="Project" required>
          {#snippet control(attributes)}
            <EntityPicker
              {...attributes}
              source={projectSource}
              emptyLabel="Choose a project"
              disabled={Boolean(editing)}
              bind:value={formProjectId}
              onchange={() => (formParentId = '')}
            />
          {/snippet}
        </FormField>
        <FormField label="Parent collection">
          {#snippet control(attributes)}
            <EntityPicker
              {...attributes}
              source={parentSource}
              emptyLabel="None (top level)"
              bind:value={formParentId}
            />
          {/snippet}
        </FormField>
        <InputField label="Description" bind:value={formDescription} />
        <div class="form-actions">
          <Button variant="primary" type="submit" disabled={mutation.busy} busy={mutation.busy}>
            {editing ? 'Save collection' : 'Create collection'}
          </Button>
          <Button variant="quiet" disabled={mutation.busy} onclick={close}>Cancel</Button>
        </div>
      </form>
    {/snippet}
  </FormDialog>
{/if}

<style>
  .collection-sidebar {
    display: flex;
    flex-direction: column;
    gap: 0.75rem;
    padding: 0.875rem;
    align-self: start;
  }
  .sidebar-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
  }
  .sidebar-header h3,
  .sidebar-section h4 {
    margin: 0;
    font-size: var(--text-body-sm);
  }
  .sidebar-section h4 {
    color: var(--foreground-muted);
    margin-bottom: 0.375rem;
  }
  .sidebar-nav {
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
  }
  .sidebar-item {
    display: flex;
    flex-direction: column;
    align-items: flex-start;
    width: 100%;
    padding: 0.375rem 0.5rem;
    border: 1px solid transparent;
    border-radius: var(--radius-item);
    background: transparent;
    color: var(--foreground);
    font: inherit;
    font-size: var(--text-body-sm);
    text-align: left;
    cursor: pointer;
  }
  .sidebar-item:hover {
    background: var(--surface-hover);
  }
  .sidebar-item.is-active {
    background: var(--surface-selected);
    border-color: var(--border-selected);
    font-weight: 600;
  }
  .collection-list {
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
  }
  .collection-row {
    display: flex;
    align-items: center;
    gap: 0.25rem;
  }
  .collection-button {
    flex: 1;
    min-width: 0;
  }
  .collection-name {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    max-width: 100%;
  }
  .collection-project {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .collection-actions {
    display: flex;
    gap: 0.125rem;
    flex-shrink: 0;
  }
  .sidebar-empty {
    margin: 0;
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
  }
</style>
