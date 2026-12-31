import { listProjects, type Project } from '#lib/domain/projects/api.js';
import { errorMessage } from '#lib/management/http.js';
import { useRole } from '#lib/session/useRole.svelte.js';
import { createEvalDataset, listEvalDatasets, type EvalDataset } from './evalApi.js';

/**
 * The existing or new dataset that a save dialog writes to. `projectId` is the
 * caller's fixed project, or blank when the user chooses one for a new dataset.
 */
export class DatasetTarget {
  datasets = $state<EvalDataset[]>([]);
  projects = $state<Project[]>([]);
  loading = $state(true);
  loadError = $state('');
  selectedDatasetId = $state('');
  selectedProjectId = $state('');
  newDatasetName = $state('');
  private reloadToken = $state(0);
  private readonly role = useRole();
  readonly canCreate = $derived(this.role.allows('POST /api/v1/evals/datasets'));

  constructor(
    readonly source: 'request' | 'logs',
    private readonly projectId: () => string | undefined,
    private readonly report: (message: string) => void
  ) {
    $effect(() => {
      const controller = new AbortController();
      const { signal } = controller;
      const project = projectId();
      void this.reloadToken;
      if (project) {
        this.selectedProjectId = project;
      }
      this.loading = true;
      this.loadError = '';
      const load = async () => {
        try {
          const [datasetRes, projectList] = await Promise.all([
            listEvalDatasets(project || undefined, signal),
            !project ? listProjects(signal).catch(() => []) : Promise.resolve([])
          ]);
          if (signal.aborted) return;
          this.datasets = datasetRes.items;
          this.projects = projectList;
          if (!this.datasets.some((dataset) => dataset.id === this.selectedDatasetId)) {
            this.selectedDatasetId = this.datasets[0]?.id ?? '';
          }
          if (project) {
            this.selectedProjectId = project;
          } else if (!projectList.some((item) => item.id === this.selectedProjectId)) {
            this.selectedProjectId = projectList[0]?.id ?? '';
          }
        } catch (cause) {
          if (!signal.aborted) {
            this.datasets = [];
            this.selectedDatasetId = '';
            this.loadError = errorMessage(cause, 'Failed to load evaluation datasets.');
          }
        } finally {
          if (!signal.aborted) {
            this.loading = false;
          }
        }
      };
      void load();
      return () => {
        controller.abort();
      };
    });
  }

  reload() {
    this.reloadToken += 1;
  }

  get offersProjects() {
    return !this.projectId() && this.projects.length > 0;
  }

  get hasValidTarget() {
    if (this.loadError) return false;
    if (this.selectedDatasetId) {
      return this.datasets.some((dataset) => dataset.id === this.selectedDatasetId);
    }
    if (!this.canCreate) return false;
    return Boolean(this.newDatasetName.trim()) && Boolean(this.projectId() || this.selectedProjectId);
  }

  projectNameFor(datasetId: string): string | undefined {
    const dataset = this.datasets.find((item) => item.id === datasetId);
    if (!dataset?.project_id) return undefined;
    return this.projects.find((project) => project.id === dataset.project_id)?.name;
  }

  // Keep a newly created dataset selected if saving the items fails.
  async create() {
    const name = this.newDatasetName.trim();
    if (!name) {
      this.report('Choose an existing dataset or enter a new dataset name.');
      return '';
    }
    const owningProjectId = this.projectId() || this.selectedProjectId;
    if (!owningProjectId) {
      this.report('Choose a project before creating a new dataset.');
      return '';
    }
    const created = await createEvalDataset({ project_id: owningProjectId, name }, crypto.randomUUID());
    this.datasets = [created, ...this.datasets];
    this.selectedDatasetId = created.id;
    this.newDatasetName = '';
    return created.id;
  }
}
