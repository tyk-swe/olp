<script lang="ts">
  import { createMutation, createQuery, useQueryClient } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import InlineQueryError from '#lib/components/InlineQueryError.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { projectOptions } from '#lib/domain/options.js';
  import { errorMessage } from '#lib/management/http.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import {
    createSavedView,
    deleteSavedView,
    groupSavedViews,
    listSavedViews,
    savedViewDirectUrl,
    savedViewFiltersToSearch,
    savedViewKeys,
    searchToSavedViewFilters,
    type FilterScope,
    type SavedView,
    type SavedViewVisibility
  } from './savedFilters.js';

  let { scope, search, apply }: { scope: FilterScope; search: string; apply: (search: string) => void } = $props();

  const role = useRole();
  const queryClient = useQueryClient();

  let name = $state('');
  let visibility = $state<SavedViewVisibility>('personal');
  let projectId = $state('');
  let selectedId = $state('');
  let error = $state('');
  let confirmingDelete = $state(false);

  const authenticated = $derived(Boolean(role.user));
  const canShareInstallation = $derived(role.globalScope && (role.role === 'owner' || role.role === 'operator'));
  const canShareProject = $derived(!role.globalScope || role.role === 'owner' || role.role === 'operator');

  const visibilityOptions = $derived.by(() => {
    const options: { value: SavedViewVisibility; label: string }[] = [{ value: 'personal', label: 'Personal' }];
    if (canShareProject) options.push({ value: 'project', label: 'Project (shared)' });
    if (canShareInstallation) options.push({ value: 'installation', label: 'Installation (shared)' });
    return options;
  });

  const viewsQuery = createQuery(() => ({
    queryKey: savedViewKeys.list(scope),
    queryFn: ({ signal }) => listSavedViews(scope, signal),
    enabled: authenticated
  }));

  const views = $derived(viewsQuery.data ?? []);
  const viewGroups = $derived(groupSavedViews(views));
  const viewSelectPlaceholder = $derived(
    authenticated && viewsQuery.isPending
      ? 'Loading saved views...'
      : viewsQuery.isError
        ? 'Unable to load saved views'
        : views.length === 0
          ? 'No saved views yet'
          : 'Choose a view'
  );
  const selectedView = $derived(views.find((entry) => entry.id === selectedId) ?? null);
  const selectedDirectUrl = $derived(
    selectedView && typeof window !== 'undefined'
      ? savedViewDirectUrl(window.location.origin, window.location.pathname, scope, selectedView.filters)
      : ''
  );

  const saveMutation = createMutation(() => ({
    mutationFn: () => {
      const filters = searchToSavedViewFilters(scope, search);
      return createSavedView({
        name: name.trim(),
        scope,
        visibility,
        project_id: visibility === 'project' ? projectId.trim() || null : null,
        filters
      });
    },
    onSuccess: (created) => {
      selectedId = created.id;
      name = '';
      error = '';
      notify(`Saved view “${created.name}”.`);
      void queryClient.invalidateQueries({ queryKey: savedViewKeys.list(scope) });
    },
    onError: (err) => {
      error = errorMessage(err, 'The saved view could not be created.');
    }
  }));

  const saveDisabled = $derived(!authenticated || saveMutation.isPending);

  const removeMutation = createMutation(() => ({
    mutationFn: async (target: SavedView) => {
      await deleteSavedView(target.id, target.etag);
      return target;
    },
    onSuccess: (deleted) => {
      if (selectedId === deleted.id) {
        selectedId = '';
      }
      error = '';
      notify(`Deleted view “${deleted.name}”.`);
      void queryClient.invalidateQueries({ queryKey: savedViewKeys.list(scope) });
    },
    onError: (err) => {
      error = errorMessage(err, 'The saved view could not be deleted.');
    }
  }));

  function deleteConfirmationBody(target: SavedView): string {
    if (target.visibility === 'installation') {
      return 'This view is shared across the installation. Deleting it removes access for all operators.';
    }
    if (target.visibility === 'project') {
      return 'This view is shared with the project. Deleting it removes access for other project members.';
    }
    return 'This personal saved view will be permanently deleted.';
  }

  async function removeSelected() {
    const target = selectedView;
    if (!authenticated || !target || !target.can_edit || confirmingDelete || removeMutation.isPending) return;
    confirmingDelete = true;
    try {
      const confirmed = await confirmAction({
        title: `Delete saved view “${target.name}”?`,
        body: deleteConfirmationBody(target),
        confirmLabel: 'Delete view',
        danger: true
      });
      if (!confirmed) return;
      removeMutation.mutate(target);
    } finally {
      confirmingDelete = false;
    }
  }

  function save(event: SubmitEvent) {
    event.preventDefault();
    if (!authenticated || saveMutation.isPending) return;
    if (!name.trim()) {
      error = 'Enter a view name.';
      return;
    }
    if (visibility === 'project' && !projectId.trim()) {
      error = 'Choose a project for a project-shared view.';
      return;
    }
    error = '';
    saveMutation.mutate();
  }

  function applySelected() {
    if (!selectedView) return;
    apply(savedViewFiltersToSearch(scope, selectedView.filters));
  }
</script>

<details class="saved-views">
  <summary class="button button-secondary">Saved views</summary>
  <div class="card panel stack">
    <div class="filter-bar">
      <SelectField
        label="Saved view"
        placeholder={viewSelectPlaceholder}
        groups={viewGroups}
        disabled={!authenticated || viewsQuery.isPending || viewsQuery.isError || views.length === 0}
        bind:value={selectedId}
      />
      <Button disabled={!selectedView || !authenticated} onclick={applySelected}>Apply view</Button>
      <CopyButton
        value={selectedDirectUrl}
        label="Copy link"
        copiedLabel="Link copied"
        disabled={!selectedView || !authenticated}
        class="button button-secondary"
      />
      <Button
        variant="quiet"
        busy={removeMutation.isPending}
        disabled={!selectedView || !selectedView.can_edit || !authenticated || confirmingDelete}
        onclick={removeSelected}
      >
        Delete view
      </Button>
    </div>
    <InlineQueryError query={viewsQuery} />
    <form class="filter-bar" onsubmit={save}>
      <InputField label="View name" maxlength={60} required disabled={saveDisabled} bind:value={name} />
      <SelectField label="Visibility" options={visibilityOptions} disabled={saveDisabled} bind:value={visibility} />
      {#if visibility === 'project'}
        <FormField label="Project">
          {#snippet control(attributes)}
            <EntityPicker
              {...attributes}
              source={projectOptions}
              emptyLabel="Choose a project"
              disabled={saveDisabled}
              bind:value={projectId}
            />
          {/snippet}
        </FormField>
      {/if}
      <Button type="submit" busy={saveMutation.isPending} disabled={!authenticated}>Save current filters</Button>
    </form>
    <FormErrorSummary message={error} />
  </div>
</details>

<style>
  .saved-views {
    min-width: 0;
  }
  .saved-views[open] {
    flex: 1 1 100%;
  }
  .panel {
    margin-top: var(--space-tight);
    padding: var(--pad-card);
  }
  .panel .filter-bar {
    margin-top: 0;
  }
  .filter-bar :global(.form-field) {
    flex: 0 1 16rem;
  }
</style>
