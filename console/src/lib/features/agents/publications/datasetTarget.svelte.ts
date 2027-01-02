import { untrack } from 'svelte';
import { createQuery, useQueryClient } from '@tanstack/svelte-query';
import { projectQueries, type Project } from '#lib/domain/projects/api.js';
import { errorMessage } from '#lib/management/http.js';
import { useRole } from '#lib/session/useRole.svelte.js';
import { createEvalDataset, evalQueries, recordCreatedEvalDataset, type EvalDataset } from './evalApi.js';

/**
 * The existing or new dataset that a save dialog writes to. `projectId` is the
 * caller's fixed project, or blank when the user chooses one for a new dataset.
 */
export class DatasetTarget {
  private selectedDatasetIdValue = $state('');
  private selectedProjectIdValue = $state('');
  private newDatasetNameValue = $state('');
  datasetError = $state('');
  projectError = $state('');
  nameError = $state('');
  private reloading = $state(false);
  private initializedDatasetScope: string | null = null;
  private initializedProjects = false;
  private scopeEpoch = 0;
  private queryScope: string | undefined;
  private readonly queryClient = useQueryClient();
  private readonly role = useRole();
  private readonly datasetsQuery;
  private readonly projectsQuery;
  readonly canCreate = $derived(this.role.allows('POST /api/v1/evals/datasets'));

  get datasets(): EvalDataset[] {
    return this.datasetsQuery.isError ? [] : (this.datasetsQuery.data?.items ?? []);
  }

  get projects(): Project[] {
    return !this.projectId() && !this.projectsQuery.isError ? (this.projectsQuery.data ?? []) : [];
  }

  get loading(): boolean {
    return this.reloading || this.datasetsQuery.isPending || (!this.projectId() && this.projectsQuery.isPending);
  }

  get loadError(): string {
    if (this.reloading || !this.datasetsQuery.isError) return '';
    return errorMessage(this.datasetsQuery.error, 'Failed to load evaluation datasets.');
  }

  get selectedDatasetId() {
    return this.selectedDatasetIdValue;
  }

  set selectedDatasetId(value: string) {
    if (this.selectedDatasetIdValue !== value) {
      this.selectedDatasetIdValue = value;
      this.datasetError = '';
      if (value) {
        this.projectError = '';
        this.nameError = '';
      }
    }
  }

  get selectedProjectId() {
    return this.selectedProjectIdValue;
  }

  set selectedProjectId(value: string) {
    if (this.selectedProjectIdValue !== value) {
      this.selectedProjectIdValue = value;
      this.projectError = '';
    }
  }

  get newDatasetName() {
    return this.newDatasetNameValue;
  }

  set newDatasetName(value: string) {
    if (this.newDatasetNameValue !== value) {
      this.newDatasetNameValue = value;
      this.nameError = '';
    }
  }

  constructor(
    readonly source: 'request' | 'logs',
    private readonly projectId: () => string | undefined,
    private readonly report: (message: string) => void
  ) {
    this.datasetsQuery = createQuery(() => ({
      ...evalQueries.datasets(this.projectId() || undefined),
      notifyOnChangeProps: 'all'
    }));
    this.projectsQuery = createQuery(() => ({
      ...projectQueries.all(),
      // Saving from logs names the dataset project even when it is fixed.
      enabled: !this.projectId() || this.source === 'logs',
      notifyOnChangeProps: 'all'
    }));

    this.queryScope = this.projectId() || undefined;

    $effect(() => {
      const project = this.projectId();
      untrack(() => {
        const scope = project || undefined;
        if (scope !== this.queryScope) {
          this.queryScope = scope;
          this.scopeEpoch += 1;
        }
        if (project) {
          this.selectedProjectId = project;
        }
        this.clearErrors();
      });
    });

    $effect(() => {
      const project = this.projectId();
      const scopeKey = project || '';
      const datasets = this.datasets;
      const datasetsSuccess = this.datasetsQuery.isSuccess;
      const datasetsError = this.datasetsQuery.isError;
      const projects = this.projects;
      const projectsSettled = Boolean(project) || this.projectsQuery.isSuccess || this.projectsQuery.isError;

      untrack(() => {
        if (datasetsError) {
          this.selectedDatasetId = '';
          this.initializedDatasetScope = null;
        } else if (datasetsSuccess) {
          const currentValid =
            Boolean(this.selectedDatasetId) && datasets.some((dataset) => dataset.id === this.selectedDatasetId);
          if (this.selectedDatasetId && !currentValid) {
            this.selectedDatasetId = datasets[0]?.id ?? '';
            this.initializedDatasetScope = scopeKey;
          } else if (this.initializedDatasetScope !== scopeKey) {
            if (!currentValid) {
              this.selectedDatasetId = datasets[0]?.id ?? '';
            }
            this.initializedDatasetScope = scopeKey;
          }
        }

        if (project) {
          this.selectedProjectId = project;
          this.initializedProjects = false;
        } else if (projectsSettled) {
          const currentProjectValid =
            Boolean(this.selectedProjectId) && projects.some((item) => item.id === this.selectedProjectId);
          if (this.selectedProjectId && !currentProjectValid) {
            this.selectedProjectId = projects[0]?.id ?? '';
            this.initializedProjects = true;
          } else if (!this.initializedProjects) {
            if (!currentProjectValid) {
              this.selectedProjectId = projects[0]?.id ?? '';
            }
            this.initializedProjects = true;
          }
        }
      });
    });
  }

  reload() {
    if (this.reloading) return;
    this.reloading = true;
    this.initializedDatasetScope = null;
    this.initializedProjects = false;
    this.clearErrors();
    const refetches: Promise<unknown>[] = [this.datasetsQuery.refetch()];
    if (!this.projectId()) {
      refetches.push(this.projectsQuery.refetch());
    }
    void Promise.all(refetches).finally(() => {
      this.reloading = false;
    });
  }

  get offersProjects() {
    return !this.projectId() && this.projects.length > 0;
  }

  projectNameFor(datasetId: string): string | undefined {
    const dataset = this.datasets.find((item) => item.id === datasetId);
    if (!dataset?.project_id) return undefined;
    return this.projectsQuery.data?.find((project) => project.id === dataset.project_id)?.name;
  }

  clearErrors() {
    this.datasetError = '';
    this.projectError = '';
    this.nameError = '';
  }

  validate(): boolean {
    this.clearErrors();
    if (this.selectedDatasetId) return true;

    if (!this.canCreate) {
      this.datasetError = 'Choose a target dataset.';
      return false;
    }

    let valid = true;
    const owningProjectId = this.projectId() || this.selectedProjectId;
    if (!owningProjectId) {
      const message = 'Choose a project before creating a new dataset.';
      this.projectError = message;
      if (!this.offersProjects) {
        this.report(message);
      }
      valid = false;
    }

    const name = this.newDatasetName.trim();
    if (!name) {
      this.nameError = 'Choose an existing dataset or enter a new dataset name.';
      valid = false;
    }

    return valid;
  }

  // Keep a newly created dataset selected if saving the items fails.
  async create() {
    if (!this.validate()) return '';
    const name = this.newDatasetName.trim();
    const queryScope = this.projectId() || undefined;
    const epoch = this.scopeEpoch;
    const owningProjectId = queryScope || this.selectedProjectId;
    const created = await createEvalDataset({ project_id: owningProjectId, name }, crypto.randomUUID());
    recordCreatedEvalDataset(this.queryClient, created, queryScope);
    if (epoch !== this.scopeEpoch || queryScope !== (this.projectId() || undefined)) return '';
    this.selectedDatasetId = created.id;
    this.newDatasetName = '';
    this.clearErrors();
    return created.id;
  }
}
