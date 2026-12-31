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
  private selectedDatasetIdValue = $state('');
  private selectedProjectIdValue = $state('');
  private newDatasetNameValue = $state('');
  datasetError = $state('');
  projectError = $state('');
  nameError = $state('');
  private readonly role = useRole();
  readonly canCreate = $derived(this.role.allows('POST /api/v1/evals/datasets'));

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
    // A request's route lookup can finish after the user picks a project.
    // Only use that result to initialize a blank selection.
    if (source === 'request') {
      $effect(() => {
        const project = projectId();
        if (project && !this.selectedProjectId) this.selectedProjectId = project;
      });
    }

    $effect(() => {
      const controller = new AbortController();
      const { signal } = controller;
      const project = projectId();
      this.loading = true;
      this.clearErrors();
      report('');
      const load = async () => {
        try {
          const [datasetRes, projectList] = await Promise.all([
            listEvalDatasets(project || undefined, signal),
            !project && this.canCreate ? listProjects(signal).catch(() => []) : Promise.resolve([])
          ]);
          if (signal.aborted) return;
          this.datasets = datasetRes.items;
          this.projects = projectList;
          if (this.datasets.length > 0 && !this.selectedDatasetId) {
            this.selectedDatasetId = this.datasets[0].id;
          }
          if (source === 'logs' && project) {
            this.selectedProjectId = project;
          } else if (!this.selectedProjectId && projectList.length > 0) {
            this.selectedProjectId = projectList[0].id;
          }
        } catch (cause) {
          if (!signal.aborted) {
            report(errorMessage(cause, 'Failed to load evaluation datasets.'));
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

  get offersProjects() {
    return !this.projectId() && this.projects.length > 0;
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
    const owningProjectId = this.projectId() || this.selectedProjectId;
    const created = await createEvalDataset({ project_id: owningProjectId, name }, crypto.randomUUID());
    this.datasets = [created, ...this.datasets];
    this.selectedDatasetId = created.id;
    this.newDatasetName = '';
    this.clearErrors();
    return created.id;
  }
}
