import { createQuery, keepPreviousData, useQueryClient } from '@tanstack/svelte-query';
import { notify } from '#lib/components/toasts.svelte.js';
import { useRole } from '#lib/session/useRole.svelte.js';
import { useAction } from '#lib/editing/action.svelte.js';
import { useMutationIntent, usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
import { formProblem } from '#lib/editing/validation.js';
import {
  acceptRemote,
  conflictNotice,
  initialConcurrentEdit,
  markConflict,
  markDirty,
  markSaved,
  overwriteAllowed,
  reconcile
} from '#lib/editing/concurrentEdit.js';
import { emptyCursorHistory, resetCursor } from '#lib/listing/pagination.js';
import { errorMessage, fieldIssues, isEtagMismatch, type FieldIssue } from '#lib/management/http.js';
import { listProviderModelPage, type CapabilityDeclaration } from '#lib/features/providers/models/models.js';
import { useCapabilityDrafts } from '#lib/features/providers/models/capabilityDrafts.js';
import { providerKeys } from '#lib/domain/providers/api.js';
import { refreshProviderChange, refreshProviderReceipt, type ProviderChangeReceipt } from './providerChanges';
import { providerEditValues, type ProviderEditValues } from './providerEditor';
import type { ExternalCredentialReference } from '#lib/features/providers/credentials/credentials.js';
import { networkCredentialPath } from '#lib/features/providers/configuration/configurationDraft.svelte.js';
import type { ProviderWrite } from './providerWrite';
import * as lifecycleActions from './providerLifecycleActions';
import * as credentialActions from '#lib/features/providers/credentials/providerCredentialActions.js';
import * as modelActions from '#lib/features/providers/models/providerModelActions.js';
import * as revisionActions from '#lib/features/providers/revisions/providerRevisionActions.js';
import { providerQueries } from '#lib/domain/providers/queries.js';
import type { Provider, ProviderCredential } from '#lib/domain/providers/api.js';

export class ProviderEditor {
  private readonly queryClient = useQueryClient();
  private readonly access = useRole();
  readonly canManage = $derived(this.access.allows('POST /api/v1/providers'));
  readonly modelPageState = $state(emptyCursorHistory());
  readonly capabilityDrafts = useCapabilityDrafts();
  readonly snapshot;
  readonly providerKinds = createQuery(providerQueries.kinds);
  readonly providerSpec = $derived(
    this.providerKinds.data?.find((candidate) => candidate.kind === this.current?.configuration.kind)
  );
  private readonly action = useAction();
  private editVersion = 0;
  private validationIssues = $state<FieldIssue[]>([]);
  private notice = $state('');
  private explicitReloadEpoch = $state(0);
  private savedDraftEpoch = $state(0);
  private referenceConflict = $state('');
  private pending = $state<ProviderChangeReceipt | null>(null);
  private refreshError = $state('');
  private editValues = $state<ProviderEditValues>();
  private sync = $state(initialConcurrentEdit());
  private readonly activateIntent = useMutationIntent();
  private readonly disableIntent = useMutationIntent();
  private readonly restoreIntent = useMutationIntent();
  private readonly revisionIntent = useMutationIntent();
  private readonly stageIntent = useMutationIntent();
  private readonly revokeIntent = useMutationIntent();
  private readonly networkCreateIntent = useMutationIntent();
  private readonly networkRevokeIntent = useMutationIntent();
  private readonly catalogIntent = useMutationIntent();

  private readonly reset = () => {
    this.notice = this.refreshError = this.referenceConflict = '';
    this.validationIssues = [];
    this.pending = null;
    this.sync = initialConcurrentEdit();
    this.editValues = undefined;
    this.explicitReloadEpoch += 1;
    this.resetModelPage();
  };

  private readonly capturePrincipal = usePrincipalLifetime(this.reset);

  private captureOwner = () => {
    const id = this.providerId();
    const epoch = this.explicitReloadEpoch;
    const principalCurrent = this.capturePrincipal();
    return () => principalCurrent() && this.providerId() === id && this.explicitReloadEpoch === epoch;
  };

  private get current() {
    const current = this.snapshot.data?.provider;
    return current?.id === this.providerId() ? current : undefined;
  }

  get view() {
    return {
      busy: this.action.key,
      error: this.action.error,
      notice: this.notice,
      validationIssues: this.validationIssues,
      refreshError: this.refreshError,
      refreshPending: Boolean(this.pending),
      referenceConflict: this.referenceConflict,
      draft: this.editValues,
      dirty: this.sync.dirty,
      canOverwrite: this.canManage && overwriteAllowed(this.sync),
      concurrentNotice: conflictNotice(this.sync),
      explicitReloadEpoch: this.explicitReloadEpoch,
      savedDraftEpoch: this.savedDraftEpoch
    } as const;
  }

  readonly touch = () => {
    this.editVersion += 1;
    this.sync = markDirty(this.sync);
  };
  readonly reportError = (message: string) => {
    this.action.check(formProblem(message));
    this.validationIssues = [];
    this.notice = '';
  };
  readonly markConflict = () => {
    this.sync = markConflict(this.sync);
  };
  readonly resetModelPage = () => {
    resetCursor(this.modelPageState);
  };

  private run = async <T>(label: string, fn: (isCurrent: () => boolean) => Promise<T>): Promise<T | undefined> => {
    if (this.action.busy) return;
    const isCurrent = this.captureOwner();
    this.notice = this.referenceConflict = '';
    this.validationIssues = [];
    let output: T | undefined;
    await this.action.run(
      () => fn(isCurrent),
      (result) => {
        if (isCurrent()) output = result;
      },
      {
        key: label,
        failure: (error) => {
          if (!isCurrent()) return '';
          if (isEtagMismatch(error)) {
            this.sync = markConflict(this.sync);
            return '';
          }
          this.validationIssues = fieldIssues(error);
          return errorMessage(error);
        }
      }
    );
    return output;
  };

  private readSnapshot = async (mutation?: { previousEtag: string; etag: string }) => {
    const isCurrent = this.captureOwner();
    const acknowledged =
      mutation &&
      !this.sync.conflict &&
      this.sync.snapshotEtag === mutation.previousEtag &&
      this.sync.remoteEtag === mutation.previousEtag;
    const result = await this.snapshot.refetch();
    if (!isCurrent()) return;
    if (result.error) throw result.error;
    if (!result.data) throw new Error('The provider snapshot is unavailable.');
    this.sync =
      acknowledged && result.data.provider.etag === mutation?.etag
        ? markSaved(mutation.etag, this.sync.dirty)
        : acceptRemote(this.sync, result.data.provider.etag);
  };

  readonly refresh = async () => {
    const isCurrent = this.captureOwner();
    await this.readSnapshot();
    if (!isCurrent()) return;
    const result = await refreshProviderChange(this.queryClient, { kind: 'details' });
    if (isCurrent() && result.kind === 'refresh-failed') throw new Error(result.message);
  };

  readonly reload = async () => {
    await this.run('reload', async (isCurrent) => {
      const result = await this.snapshot.refetch();
      if (!isCurrent()) return;
      if (result.error) throw result.error;
      if (!result.data) throw new Error('The provider snapshot is unavailable.');
      this.sync = markSaved(result.data.provider.etag, false);
      if (this.providerSpec) this.editValues = providerEditValues(result.data.provider);
      this.pending = null;
      this.refreshError = '';
      this.resetIntents();
      this.explicitReloadEpoch += 1;
      this.capabilityDrafts.clear();
    });
  };

  private observe = async (receipt: ProviderChangeReceipt, isCurrent: () => boolean) => {
    if (!isCurrent()) return;
    if (!receipt.followUp) notify(receipt.notice);
    await this.settle(receipt, isCurrent);
  };

  private settle = async (receipt: ProviderChangeReceipt, isCurrent: () => boolean) => {
    this.pending = receipt;
    this.notice = receipt.followUp ? receipt.notice : '';
    this.refreshError = '';
    const result = await refreshProviderReceipt(
      this.queryClient,
      receipt,
      () => this.readSnapshot(receipt.snapshot),
      isCurrent
    );
    if (result.kind === 'stale') return;
    if (result.kind === 'refresh-failed') {
      this.refreshError = result.message;
      return;
    }
    this.pending = null;
  };

  readonly retryRefresh = async () => {
    const receipt = this.pending;
    if (receipt) await this.run('refresh', (isCurrent) => this.settle(receipt, isCurrent));
  };

  private readonly write: ProviderWrite = {
    writable: () => (this.canManage ? this.current : undefined),
    canWrite: (provider) => this.canManage && provider.id === this.providerId(),
    run: this.run,
    observe: this.observe,
    resetModelPage: this.resetModelPage
  };

  private resetIntents() {
    this.activateIntent.reset();
    this.disableIntent.reset();
    this.restoreIntent.reset();
    this.revisionIntent.reset();
    this.stageIntent.reset();
    this.revokeIntent.reset();
    this.networkCreateIntent.reset();
    this.networkRevokeIntent.reset();
    this.catalogIntent.reset();
  }

  private readonly markDraftSaved = (etag: string, stillDirty: boolean) => {
    this.sync = markSaved(etag, stillDirty);
    this.savedDraftEpoch += 1;
    this.activateIntent.reset();
    this.disableIntent.reset();
    this.restoreIntent.reset();
  };

  private readonly showReferenceConflict = (message: string) => {
    this.referenceConflict = message;
  };

  private readonly selectNetworkCredential = (credentialId: string) => {
    this.editValues?.document.set(networkCredentialPath, credentialId);
    this.touch();
  };

  readonly saveDraft = () => this.saveConfiguration(false);
  readonly overwrite = async () => {
    if (this.view.canOverwrite) await this.saveConfiguration(true);
  };
  private saveConfiguration = (overwrite: boolean) =>
    lifecycleActions.saveDraft(this.write, this.queryClient, {
      overwrite,
      snapshotEtag: this.sync.snapshotEtag,
      values: this.editValues,
      version: () => this.editVersion,
      onSaved: this.markDraftSaved
    });
  readonly probe = () => lifecycleActions.probe(this.write, this.sync.dirty);
  readonly activate = () => lifecycleActions.activate(this.write, this.activateIntent, this.sync.dirty);
  readonly disable = () => lifecycleActions.disable(this.write, this.disableIntent, this.showReferenceConflict);
  readonly restoreDraft = () => lifecycleActions.restoreAsDraft(this.write, this.restoreIntent);

  readonly stageCredential = (credential: string | ExternalCredentialReference) =>
    credentialActions.stageCredential(this.write, this.stageIntent, credential);
  readonly revokeCredential = (credential: ProviderCredential) =>
    credentialActions.revokeCredential(this.write, this.revokeIntent, credential);
  readonly stageNetworkCredential = (secret: string) =>
    credentialActions.stageNetworkCredential(
      this.write,
      this.networkCreateIntent,
      secret,
      this.selectNetworkCredential
    );
  readonly revokeNetworkCredential = (credentialId: string) =>
    credentialActions.retireNetworkCredential(this.write, this.networkRevokeIntent, credentialId);

  readonly compareListing = () => modelActions.compareListing(this.write);
  readonly discoverModels = () => modelActions.discoverModels(this.write);
  readonly declareModels = (input: string) => modelActions.declareModels(this.write, input, this.reportError);
  readonly reviewModel = (
    provider: Provider,
    modelId: string,
    enabled: boolean,
    capabilities: CapabilityDeclaration[]
  ) => modelActions.reviewModel(this.write, provider, { modelId, enabled, capabilities });
  readonly certifyModel = (provider: Provider, modelId: string) =>
    modelActions.certifyModel(this.write, provider, modelId);
  readonly acceptCatalog = (digest: string, models: string[]) =>
    modelActions.acceptCatalog(this.write, this.catalogIntent, digest, models);

  readonly restoreRevision = (revisionId: string, revision: number) =>
    revisionActions.restoreRevision(this.write, this.revisionIntent, { revisionId, revision });
  readonly compareRevisions = (from: string, to: string) =>
    revisionActions.compareRevisions(this.write, this.current, from, to);

  constructor(private readonly providerId: () => string) {
    this.snapshot = createQuery(() => {
      const id = providerId();
      const cursor = this.modelPageState.cursor;
      return {
        queryKey: providerKeys.models(id, cursor),
        queryFn: ({ signal }) => listProviderModelPage(id, cursor, signal),
        enabled: Boolean(id),
        placeholderData: keepPreviousData
      };
    });
    $effect(() => {
      const value = this.snapshot.data?.provider;
      if (!value || value.id !== this.providerId() || !this.providerSpec) return;
      const next = reconcile(this.sync, value.etag);
      if (next.state !== this.sync) this.sync = next.state;
      if (next.hydrate) this.editValues = providerEditValues(value);
    });
  }
}
