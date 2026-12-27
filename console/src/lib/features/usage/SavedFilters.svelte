<script lang="ts">
  import { createMutation, createQuery, useQueryClient } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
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
  let fieldErrors = $state<{ name?: string; project?: string }>({});
  let copied = $state(false);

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
  const selectedView = $derived(views.find((entry) => entry.id === selectedId) ?? null);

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
      fieldErrors = {};
      void queryClient.invalidateQueries({ queryKey: savedViewKeys.list(scope) });
    },
    onError: (err) => {
      error = errorMessage(err, 'The saved view could not be created.');
    }
  }));

  const removeMutation = createMutation(() => ({
    mutationFn: () => {
      if (!selectedView) throw new Error('Choose a saved view to delete.');
      return deleteSavedView(selectedView.id, selectedView.etag);
    },
    onSuccess: () => {
      selectedId = '';
      error = '';
      void queryClient.invalidateQueries({ queryKey: savedViewKeys.list(scope) });
    },
    onError: (err) => {
      error = errorMessage(err, 'The saved view could not be deleted.');
    }
  }));

  function save(event: SubmitEvent) {
    event.preventDefault();
    const nextErrors: { name?: string; project?: string } = {};
    if (!name.trim()) {
      nextErrors.name = 'Enter a view name.';
    }
    if (visibility === 'project' && !projectId.trim()) {
      nextErrors.project = 'Choose a project for a project-shared view.';
    }
    fieldErrors = nextErrors;
    if (nextErrors.name || nextErrors.project) {
      error = '';
      return;
    }
    error = '';
    saveMutation.mutate();
  }

  function applySelected() {
    if (!selectedView) return;
    apply(savedViewFiltersToSearch(scope, selectedView.filters));
  }

  async function copyLink() {
    if (!selectedView) return;
    const url = savedViewDirectUrl(window.location.origin, window.location.pathname, scope, selectedView.filters);
    try {
      await navigator.clipboard.writeText(url);
      copied = true;
      error = '';
      setTimeout(() => {
        copied = false;
      }, 2000);
    } catch {
      error = 'Clipboard access is unavailable in this browser.';
    }
  }
</script>

<details class="saved-views">
  <summary class="button button-secondary">Saved views</summary>
  <div class="card panel stack">
    <div class="filter-bar">
      <SelectField
        label="Saved view"
        placeholder={views.length === 0 ? 'No saved views yet' : 'Choose a view'}
        groups={viewGroups}
        disabled={!authenticated || views.length === 0}
        bind:value={selectedId}
      />
      <Button disabled={!selectedView || !authenticated} onclick={applySelected}>Apply view</Button>
      <Button variant="secondary" disabled={!selectedView || !authenticated} onclick={copyLink}>
        {copied ? 'Link copied' : 'Copy link'}
      </Button>
      <Button
        variant="quiet"
        busy={removeMutation.isPending}
        disabled={!selectedView || !selectedView.can_edit || !authenticated}
        onclick={() => removeMutation.mutate()}
      >
        Delete view
      </Button>
    </div>
    <form class="filter-bar" novalidate onsubmit={save}>
      <InputField
        label="View name"
        maxlength={60}
        required
        disabled={!authenticated}
        error={fieldErrors.name}
        oninput={() => {
          if (fieldErrors.name) fieldErrors = { ...fieldErrors, name: undefined };
        }}
        bind:value={name}
      />
      <SelectField
        label="Visibility"
        options={visibilityOptions}
        disabled={!authenticated}
        onchange={() => {
          if (fieldErrors.project) fieldErrors = { ...fieldErrors, project: undefined };
        }}
        bind:value={visibility}
      />
      {#if visibility === 'project'}
        <FormField label="Project" required error={fieldErrors.project}>
          {#snippet control(attributes)}
            <EntityPicker
              {...attributes}
              source={projectOptions}
              emptyLabel="Choose a project"
              onchange={() => {
                if (fieldErrors.project) fieldErrors = { ...fieldErrors, project: undefined };
              }}
              bind:value={projectId}
            />
          {/snippet}
        </FormField>
      {/if}
      <Button type="submit" busy={saveMutation.isPending} disabled={!authenticated}>Save current filters</Button>
    </form>
    <FormErrorSummary message={error || (viewsQuery.isError ? errorMessage(viewsQuery.error) : '')} />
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
