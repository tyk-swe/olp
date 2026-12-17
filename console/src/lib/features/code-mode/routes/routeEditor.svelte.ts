import { createQuery } from '@tanstack/svelte-query';
import { confirmAction } from '#lib/components/confirm.js';
import {
  publishCodeRouteWithRecovery,
  saveCodeRoute,
  type CodeAccount,
  type CodePool,
  type CodeRoute,
  type CodeRouteWrite
} from '#lib/features/code-mode/api.js';
import {
  isRunnerAccount,
  poolAccounts,
  poolAdapters,
  poolModels,
  usesPairedRunner
} from '#lib/features/code-mode/inventory.js';
import {
  adapterLabel,
  poolKindLabels,
  runnerProtocol,
  type PaidTargetOption
} from '#lib/features/code-mode/presentation.js';
import { codeQueries } from '../queries.svelte.js';
import { initialRouteDraft, needsGeminiTranslation, validateRoute, type RouteDraft } from './routeDraft.js';

export type RouteEditorInitial = { current: CodeRoute | undefined; paid: boolean };

export type RouteEditorInputs = {
  projectId: string;
  pools: CodePool[];
  providers: PaidTargetOption[];
  accounts: CodeAccount[];
  allowed: boolean;
};

export class RouteEditorState {
  private readonly initial: CodeRoute | undefined;
  persisted = $state<CodeRoute | undefined>();
  pendingPublishRequestId = $state<string | null>(null);
  draft = $state<RouteDraft>(initialRouteDraft(undefined));
  private fillModels = $state(false);

  private readInputs() {
    return this.inputs();
  }

  readonly selectedPool = $derived(
    this.readInputs().pools.find(
      (pool) => pool.id === this.draft.poolId && pool.project_id === this.readInputs().projectId
    )
  );
  readonly personal = $derived(this.selectedPool?.kind === 'personal');
  private readonly scoped;

  private readScoped() {
    return this.scoped;
  }

  readonly loading = $derived(this.readInputs().allowed && this.personal && this.readScoped().isPending);
  readonly referenceError = $derived(this.readInputs().allowed && this.personal ? this.readScoped().error : null);
  readonly inventory = $derived.by(() => {
    if (!this.personal) return this.readInputs().accounts;
    const scoped = this.readScoped();
    return this.readInputs().allowed && scoped.isSuccess ? scoped.data : [];
  });
  readonly assignment = $derived(
    this.selectedPool && this.personal
      ? { ...this.selectedPool, account_ids: this.inventory.map((account) => account.id), runner_models: undefined }
      : this.selectedPool
  );
  readonly assigned = $derived(poolAccounts(this.assignment, this.inventory));
  readonly requiresTranslation = $derived(
    this.draft.enabled &&
      !this.draft.translation &&
      needsGeminiTranslation(
        this.assigned,
        this.draft.models,
        this.draft.paidParticipation ? this.draft.paidTargets : {}
      )
  );
  readonly runners = $derived(
    this.assigned.filter(
      (account) =>
        account.project_id === this.inputs().projectId &&
        account.enabled &&
        account.runner?.billing === 'metered' &&
        runnerProtocol(account.adapter) !== 'gemini'
    )
  );
  readonly paired = $derived(
    usesPairedRunner(
      this.assigned,
      this.draft.models,
      this.draft.paidParticipation ? this.draft.paidTargets : {},
      this.draft.paidParticipation ? this.draft.paidFallbackTargets : {}
    )
  );
  readonly poolModelSuggestions = $derived(poolModels(this.assignment, this.inventory));
  readonly selectedAdapters = $derived(poolAdapters(this.assignment, this.inventory));
  readonly hasCodex = $derived(this.selectedAdapters.includes('codex'));
  readonly researchAccounts = $derived(
    this.inventory.filter(
      (account) =>
        account.project_id === this.inputs().projectId &&
        account.research_eligible &&
        account.research_services?.length &&
        this.assignment?.account_ids.includes(account.id)
    )
  );
  readonly showResearchSection = $derived(this.draft.research || this.researchAccounts.length > 0);
  readonly hasRunnerWithoutModels = $derived(
    Boolean(
      this.assignment &&
      !this.poolModelSuggestions.length &&
      this.assignment.account_ids.some((id) =>
        this.inventory.some((account) => account.id === id && isRunnerAccount(account))
      )
    )
  );

  constructor(
    initial: RouteEditorInitial,
    private readonly inputs: () => RouteEditorInputs
  ) {
    this.initial = initial.current;
    this.persisted = initial.current;
    this.draft = initialRouteDraft(initial.current, initial.paid);
    this.scoped = createQuery(() => {
      const { projectId, allowed } = inputs();
      return codeQueries.poolAccounts(projectId, allowed && this.personal ? this.draft.poolId : '');
    });

    $effect(() => {
      if (this.draft.research && !this.draft.researchAccount && this.researchAccounts.length === 1) {
        this.draft.researchAccount = this.researchAccounts[0].id;
      }
    });

    $effect(() => {
      if (!this.fillModels || this.loading) return;
      this.fillModels = false;
      if (!this.draft.models.length && !this.draft.paidParticipation) {
        this.draft.models = this.poolModelSuggestions;
      }
    });
  }

  selectPool = (nextPoolId: string) => {
    const usingSuggestions =
      this.draft.models.length === this.poolModelSuggestions.length &&
      this.draft.models.every((model, index) => model === this.poolModelSuggestions[index]);
    this.fillModels =
      !this.initial && !this.draft.paidParticipation && (this.draft.models.length === 0 || usingSuggestions);
    if (this.fillModels) this.draft.models = [];
    this.draft.poolId = nextPoolId;
    this.draft.researchAccount = '';
  };

  clearPendingPublish = () => {
    this.pendingPublishRequestId = null;
  };

  poolOptionLabel = (pool: CodePool): string => {
    const adapters = (
      pool.id === this.draft.poolId ? this.selectedAdapters : poolAdapters(pool, this.inputs().accounts)
    ).map(adapterLabel);
    const suffix = adapters.length ? ` · ${adapters.join(', ')}` : '';
    return `${pool.name} (${poolKindLabels[pool.kind]}${suffix})`;
  };

  validate = (mode: 'primary' | 'secondary') =>
    validateRoute({
      ...this.draft,
      requiresTranslation: mode === 'primary' && this.requiresTranslation && !this.pendingPublishRequestId,
      projectId: this.inputs().projectId,
      providers: this.inputs().providers,
      runners: this.runners,
      researchAccounts: this.researchAccounts
    });

  confirmPublish = async (input: CodeRouteWrite, mode: 'primary' | 'secondary'): Promise<boolean> => {
    if (mode !== 'primary' || !input.codex_cli_identity || this.pendingPublishRequestId) return true;
    return confirmAction({
      title: `Publish ${input.slug} with Codex CLI identity?`,
      body: 'Codex CLI identity compatibility normalizes client identity headers and request structure on native Codex traffic. This may violate provider terms and risk account suspension.',
      confirmLabel: 'Publish'
    });
  };

  saveDraft = async (input: CodeRouteWrite, requestId: string) => {
    const saved = await saveCodeRoute(
      this.persisted
        ? { kind: 'update', body: input, current: this.persisted }
        : { kind: 'create', body: input, requestId }
    );
    this.persisted = saved;
    return saved;
  };

  saveAndPublish = async (input: CodeRouteWrite, requestId: string) => {
    if (this.persisted && this.pendingPublishRequestId) {
      const published = await publishCodeRouteWithRecovery(
        this.persisted,
        this.pendingPublishRequestId,
        (next) => (this.pendingPublishRequestId = next)
      );
      this.persisted = published;
      return published;
    }
    const saved = await saveCodeRoute(
      this.persisted
        ? { kind: 'update', body: input, current: this.persisted }
        : { kind: 'create', body: input, requestId: `${requestId}-save` }
    );
    this.persisted = saved;
    const published = await publishCodeRouteWithRecovery(
      saved,
      `${requestId}-publish`,
      (next) => (this.pendingPublishRequestId = next)
    );
    this.persisted = published;
    return published;
  };
}
