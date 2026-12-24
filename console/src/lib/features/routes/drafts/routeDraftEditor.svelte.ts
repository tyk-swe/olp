import { goto } from '$app/navigation';
import { resolve } from '$app/paths';
import { createQuery, useQueryClient } from '@tanstack/svelte-query';
import { confirmAction } from '#lib/components/confirm.js';
import { notify } from '#lib/components/toasts.svelte.js';
import { providerQueries } from '#lib/domain/providers/api.js';
import { publicationQueries } from '#lib/domain/publications/api.js';
import { catalogKeys, routeKeys, type ActiveRoute, routeQueries } from '#lib/domain/routes/api.js';
import { useMutation } from '#lib/editing/action.svelte.js';
import {
  beginReload,
  conflictNotice,
  initialConcurrentEdit,
  markConflict,
  markDirty,
  overwriteAllowed,
  reconcile
} from '#lib/editing/concurrentEdit.js';
import { guardUnsavedChanges } from '#lib/editing/unsavedChanges.js';
import { overviewKeys } from '#lib/features/overview/api.js';
import { emptyCursorHistory, resetCursor } from '#lib/listing/pagination.js';
import { debouncedSearch } from '#lib/listing/search.svelte.js';
import { ApiProblem, errorMessage, isEtagMismatch } from '#lib/management/http.js';
import { validRouteSlug } from '#lib/routeIdentity.js';
import { useRole } from '#lib/session/useRole.svelte.js';
import { activateRoute, createRoute, deleteRouteDraft, getRouteDraft, updateRoute, type RouteDraft } from '../api.js';
import { routePublishHandoff } from '../routePublishHandoff.svelte.js';
import { getRoute } from '../revisions/revisionApi.js';
import { discoveredOperations } from '../routing/inspectionDialects.js';
import { emptyBehavior, parseSelectors, type RouteBehavior } from './routeBehavior.js';
import { hydrateRouteBehavior, hydrateRouteTargets } from './routeDraftHydration.js';
import { validateCreateRoute, validateReplaceRoute } from './routeDraftInput.js';
import {
  missingModelIDs,
  newTarget,
  sharedOperations,
  toRouteModelOptions,
  type EditableTarget
} from './routeTargetModel.js';

export class RouteDraftEditorState {
  private readonly action = useMutation<'slug' | 'overallTimeoutMs' | 'maxAttempts' | 'targets'>();
  private readonly queryClient = useQueryClient();
  private readonly access = useRole();
  readonly published;
  readonly draft;
  readonly cloneSource;
  readonly isNew;
  readonly isCloning;
  private readonly draftRequested;
  get isDraft() {
    return (
      this.draftRequested || (this.published.error instanceof ApiProblem && this.published.error.problem.status === 404)
    );
  }
  get resource() {
    return this.isDraft ? this.draft : this.published;
  }
  get configuration() {
    return this.isDraft ? this.draft.data : this.published.data?.latest_revision;
  }
  get canManage() {
    if (this.isNew) return this.access.allows('POST /api/v1/routes');
    if (this.isDraft) return this.access.allows('POST /api/v1/route-drafts/{draft_id}/activate');
    return this.published.data?.state === 'active' && this.access.allows('PUT /api/v1/routes/{route_id}');
  }
  modelSearch = $state('');
  private appliedSearch = $state('');
  modelPages = $state(emptyCursorHistory());
  searchModels = debouncedSearch(() => {
    this.appliedSearch = this.modelSearch.trim();
    resetCursor(this.modelPages);
  });
  providerModels = createQuery(() => providerQueries.enabledModels(this.modelPages.cursor, this.appliedSearch));
  dialects = createQuery(() => routeQueries.dialects());
  operationOptions = $derived(discoveredOperations(this.dialects.data?.items ?? []));
  slug = $state('');
  projectId = $state('');
  targets = $state<EditableTarget[]>([]);
  private missingModels = $derived(missingModelIDs(this.targets, this.providerModels.data?.items ?? []));
  selectedModels = createQuery(() => providerQueries.selectedModels(this.missingModels));
  modelOptions = $derived(
    toRouteModelOptions([...(this.providerModels.data?.items ?? []), ...(this.selectedModels.data?.items ?? [])])
  );
  private chosenOperations = $state<string[]>();
  private automaticOperations = $derived(sharedOperations(this.targets, this.modelOptions));
  get operations() {
    return this.chosenOperations ?? this.automaticOperations;
  }
  set operations(value: string[]) {
    this.chosenOperations = value;
  }
  overallTimeoutMs = $state<number | undefined>(120000);
  maxAttempts = $state<number | undefined>(2);
  private chosenFidelity = $state<RouteDraft['fidelity']>();
  get fidelity(): RouteDraft['fidelity'] {
    return (
      this.chosenFidelity ?? {
        mode:
          this.isNew && !this.behavior.passthrough && this.operations.includes('generation') ? 'transformed' : 'strict'
      }
    );
  }
  set fidelity(value: RouteDraft['fidelity']) {
    this.chosenFidelity = value;
  }
  behavior = $state<RouteBehavior>(emptyBehavior());
  toolsets = createQuery(() => ({
    ...publicationQueries.list('toolsets'),
    enabled: this.behavior.tool_execution === 'gateway'
  }));
  selectorsText = $state('[]');
  selectors = $derived(parseSelectors(this.selectorsText));
  sync = $state(initialConcurrentEdit());
  concurrentNotice = $derived(conflictNotice(this.sync));
  get fieldErrors() {
    return this.action.fieldErrors;
  }
  get busy() {
    return this.action.key;
  }
  get errorMessage() {
    return this.action.error;
  }
  editorValues = $derived({
    slug: this.slug,
    operations: this.operations,
    overallTimeoutMs: this.overallTimeoutMs,
    maxAttempts: this.maxAttempts,
    targets: this.targets,
    projectId: this.projectId,
    fidelity: this.fidelity,
    behavior: { ...this.behavior, selectors: typeof this.selectors === 'string' ? [] : this.selectors },
    selectorsError: typeof this.selectors === 'string' ? this.selectors : null
  });

  constructor(routeId = '', draft = false, modelId = '', cloneId = '') {
    this.isNew = !routeId;
    this.isCloning = this.isNew && Boolean(cloneId);
    this.published = createQuery(() => ({
      queryKey: routeKeys.detail(routeId),
      queryFn: ({ signal }) => getRoute(routeId, signal),
      enabled: Boolean(routeId) && !draft,
      retry: false
    }));
    this.draftRequested = draft;
    this.draft = createQuery(() => ({
      queryKey: routeKeys.draft(routeId),
      queryFn: ({ signal }) => getRouteDraft(routeId, signal),
      enabled: this.isDraft
    }));
    this.cloneSource = createQuery(() => ({
      queryKey: [...routeKeys.detail(cloneId), 'clone'] as const,
      queryFn: async ({ signal }) => {
        const source = await getRoute(cloneId, signal);
        if (source.state !== 'active') {
          throw new Error('Retired routes cannot be cloned.');
        }
        return source;
      },
      enabled: this.isCloning,
      retry: false
    }));
    guardUnsavedChanges(() => this.sync.dirty);
    if (this.isNew) {
      this.targets = [newTarget(modelId)];
      if (this.isCloning) {
        let hydrated = false;
        $effect(() => {
          const source = this.cloneSource.data;
          if (!source || hydrated || this.sync.dirty) return;
          hydrated = true;
          this.hydrateFrom(`${source.slug}-copy`, source.project_id, source.latest_revision);
        });
      } else {
        $effect(() => {
          const suggestion = this.modelOptions.find((model) => model.id === modelId)?.upstreamModel;
          if (suggestion && validRouteSlug(suggestion) && !this.slug && !this.sync.dirty) this.slug = suggestion;
        });
      }
      return;
    }
    $effect(() => {
      const resource = this.resource.data;
      const current = this.configuration;
      if (!resource || !current) return;
      const next = reconcile(this.sync, resource.etag);
      if (next.state !== this.sync) this.sync = next.state;
      if (!next.hydrate) return;
      this.hydrateFrom(resource.slug, resource.project_id, current);
    });
  }

  private hydrateFrom(
    slug: string,
    projectId: string | null | undefined,
    current: NonNullable<RouteDraftEditorState['configuration']>
  ) {
    this.slug = slug;
    this.projectId = projectId ?? '';
    this.operations = [...current.operations];
    this.overallTimeoutMs = current.overall_timeout_ms;
    this.maxAttempts = current.max_attempts;
    this.fidelity = current.fidelity;
    this.behavior = hydrateRouteBehavior(current);
    this.selectorsText = JSON.stringify(current.selectors, null, 2);
    this.targets = hydrateRouteTargets(current);
  }

  touch = () => {
    this.sync = markDirty(this.sync);
  };

  reload = async () => {
    await this.action.run(
      async () => {
        await this.resource.refetch({ throwOnError: true });
      },
      () => {
        this.sync = beginReload(this.sync);
      },
      { key: 'reload' }
    );
  };

  toggleOperation = (operation: string, checked: boolean) => {
    if (this.operations.includes(operation) === checked) return;
    this.operations = checked ? [...this.operations, operation] : this.operations.filter((item) => item !== operation);
    this.touch();
  };

  addTarget = () => {
    this.targets = [...this.targets, newTarget()];
    this.touch();
  };

  removeTarget = (index: number) => {
    this.targets = this.targets.filter((_, targetIndex) => targetIndex !== index);
    this.touch();
  };

  private readonly feedback = {
    key: 'save',
    serverFields: {
      slug: 'slug',
      max_attempts: 'maxAttempts',
      overall_timeout_ms: 'overallTimeoutMs',
      targets: 'targets',
      'targets.priority': 'targets',
      'targets.weight': 'targets',
      'targets.timeout_ms': 'targets',
      'targets.tags': 'targets'
    },
    failure: (error: unknown) => {
      if (!isEtagMismatch(error)) return errorMessage(error);
      this.sync = markConflict(this.sync);
      return '';
    }
  } as const;

  private finish = async (routeId: string, revision: number, slug: string) => {
    this.sync = initialConcurrentEdit();
    for (const queryKey of [routeKeys.lists, routeKeys.revisions(routeId), catalogKeys.root, overviewKeys.root]) {
      void this.queryClient.invalidateQueries({ queryKey });
    }
    routePublishHandoff.set({ slug, revision });
    notify(`Route published as revision ${revision}.`, 'success', {
      label: 'Test in Playground',
      href: resolve(`playground?route=${encodeURIComponent(slug)}`)
    });
    await goto(resolve('routes'));
  };

  private publishedRoute = (route: ActiveRoute) => {
    this.queryClient.setQueryData(routeKeys.detail(route.id), route);
    return this.finish(route.id, route.latest_revision.revision, route.slug);
  };

  get canOverwrite() {
    return this.isDraft && this.canManage && overwriteAllowed(this.sync);
  }
  overwrite = async () => {
    if (this.canOverwrite) await this.save(true);
  };

  save = async (overwrite = false) => {
    if (!this.canManage || this.busy) return;
    if (this.isNew) {
      const creation = validateCreateRoute(this.editorValues, this.modelOptions);
      if (!this.action.check(creation)) return;
      return this.action.submit(creation.value, createRoute, this.publishedRoute, this.feedback);
    }
    const replacement = validateReplaceRoute(this.editorValues);
    if (!this.action.check(replacement)) return;
    const etag = this.sync.snapshotEtag;
    const resource = this.resource.data;
    if (!etag || !resource) return;
    const id = resource.id;
    const input = replacement.value;
    if (!this.isDraft) {
      return this.action.submit({ id, etag, input }, updateRoute, this.publishedRoute, this.feedback);
    }
    return this.action.submit(
      { id, etag: overwrite ? undefined : etag, input: this.sync.dirty ? input : undefined },
      activateRoute,
      (activation) => {
        void this.queryClient.invalidateQueries({ queryKey: routeKeys.draft(id) });
        return this.finish(activation.route_id, activation.revision, this.slug.trim() || resource.slug);
      },
      this.feedback
    );
  };

  remove = async (current: RouteDraft) => {
    if (!this.isDraft || !this.canManage || this.busy) return;
    const confirmed = await confirmAction({
      title: `Delete draft ${current.slug}?`,
      body: 'The draft is removed. Live revisions are not affected.',
      confirmLabel: 'Delete draft',
      danger: true
    });
    if (!confirmed) return;
    await this.action.run(
      () => deleteRouteDraft(current.id, current.etag),
      async () => {
        void this.queryClient.invalidateQueries({ queryKey: routeKeys.lists });
        this.sync = initialConcurrentEdit();
        await goto(resolve('routes'));
      },
      { key: 'delete' }
    );
  };
}
