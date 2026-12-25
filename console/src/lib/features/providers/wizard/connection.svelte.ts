import { createQuery, useQueryClient } from '@tanstack/svelte-query';
import type { QueryClient } from '@tanstack/svelte-query';
import { useMutationIntent, usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
import {
  type Provider,
  type ProviderKindCapability,
  type ProviderVendor,
  type ProviderProfile,
  providerKeys,
  providerQueries
} from '#lib/domain/providers/api.js';
import { useRole } from '#lib/session/useRole.svelte.js';
import { GrantEnrollmentState } from '#lib/features/providers/credentials/grantEnrollment.svelte.js';
import { refreshProviderReceipt } from '../providerChanges';
import type { ProviderDraft } from '../providerEditor';
import { probeSummary } from '../providerReadiness';
import { testProviderConnection } from '../providers';
import {
  isLiveGrant,
  resolveConnectionProgress,
  saveProviderConnection,
  type ConnectionInput,
  type ConnectionProgress
} from './connectionProgress';
import type { ConnectionDraft } from './connectionDraft.svelte';
import { connectionServerFields, validateConnection, type ConnectionField } from './connectionValidation';
import type { WizardOperation } from './operation.svelte';
import type { SavedProvider } from './savedProvider.svelte';

type Dependencies = {
  operation: WizardOperation;
  saved: SavedProvider;
  form: ConnectionDraft;
  canManage: () => boolean;
  startModels: (manual: boolean, seed: string, isCurrent: () => boolean) => Promise<void>;
};

async function holdsLiveGrant(client: QueryClient, provider: Provider) {
  if (!provider.draft_credential_id) return false;
  const credentials = await client.fetchQuery({ ...providerQueries.credentials(provider.id), staleTime: 0 });
  return isLiveGrant(credentials, provider.draft_credential_id, provider.configuration.profile_revision);
}

function validateSubmission(
  client: QueryClient,
  draft: ProviderDraft,
  spec: ProviderKindCapability,
  credentialAlreadyStored: boolean
) {
  return validateConnection(draft, spec, {
    credentialAlreadyStored,
    profiles: client.getQueryData<ProviderProfile[]>(providerKeys.profiles()),
    vendors: client.getQueryData<ProviderVendor[]>(providerKeys.vendors())
  });
}

function useWizardGrant({ operation, saved, form, canManage, startModels }: Dependencies) {
  const queryClient = useQueryClient();
  const access = useRole();
  const principal = access.user?.id;
  const enrollment = new GrantEnrollmentState({
    allowed: () => canManage() && access.user?.id === principal,
    error: (message, cause) => operation.report(message, cause),
    completed: async (_completion, { isCurrent }) => {
      await queryClient.invalidateQueries({ queryKey: providerKeys.credentials(saved.id) }, { throwOnError: true });
      if (!isCurrent()) return;
      await saved.refetch();
      if (isCurrent()) await startModels(form.manual, form.draft?.model.trim() ?? '', isCurrent);
    }
  });
  const draftCredentials = createQuery(() => ({
    ...providerQueries.credentials(saved.id),
    enabled: form.grantRequired && Boolean(saved.provider?.draft_credential_id)
  }));
  return {
    enrollment,
    get enrolled() {
      return isLiveGrant(draftCredentials.data, saved.provider?.draft_credential_id, form.draft?.profileRevision);
    }
  };
}

export function useWizardConnection(dependencies: Dependencies) {
  const { operation, saved, form, canManage, startModels } = dependencies;
  const queryClient = useQueryClient();
  const createIntent = useMutationIntent();
  const rotateIntent = useMutationIntent();
  let progress = $state.raw<ConnectionProgress | undefined>();
  const grant = useWizardGrant(dependencies);
  usePrincipalLifetime(() => {
    progress = undefined;
    grant.enrollment.input = '';
  });
  async function continueSetup(isCurrent: () => boolean) {
    operation.announce('');
    const notice = 'Provider saved.';
    const refreshed = await refreshProviderReceipt(
      queryClient,
      { change: { kind: 'connection' }, notice },
      saved.refetch,
      isCurrent
    );
    if (refreshed.kind === 'stale') return;
    if (refreshed.kind === 'refresh-failed') return operation.reportRefreshFailure(refreshed.message);
    const { provider } = refreshed.value;
    const enrolled = !form.grantRequired || (await holdsLiveGrant(queryClient, provider));
    if (!isCurrent()) return;
    if (enrolled) await startModels(form.manual, form.draft?.model.trim() ?? '', isCurrent);
    else await grant.enrollment.start(provider);
    if (isCurrent() && (enrolled || grant.enrollment.enrollment)) progress = undefined;
  }
  function save(input: ConnectionInput, draft: ProviderDraft, serverFields: Readonly<Record<string, ConnectionField>>) {
    return operation.run(
      'create',
      async (isCurrent) => {
        const previous =
          progress?.phase === 'saved' && !saved.provider ? (await saved.refetch()).provider : saved.provider;
        if (!isCurrent()) return;

        progress = resolveConnectionProgress(input, progress, previous);
        return saveProviderConnection(progress, {
          createIntent,
          rotateIntent,
          isCurrent,
          setProgress: (value) => {
            progress = value;
          },
          setNotice: operation.announce
        });
      },
      {
        serverFields,
        accept: async (submission, isCurrent) => {
          if (!submission) return;
          draft.credential = '';

          saved.adopt(submission.id);
          await continueSetup(isCurrent);
        }
      }
    );
  }
  return {
    grant: grant.enrollment,
    get started() {
      return progress !== undefined;
    },
    get grantEnrolled() {
      return grant.enrolled;
    },
    async testConnection() {
      const { draft, spec } = form;
      const busy = operation.busy || grant.enrollment.busy;
      if (!canManage() || busy || !draft || !spec || form.grantRequired) return;
      const checked = validateSubmission(queryClient, draft, spec, false);
      if (!operation.check(checked)) return;
      const { configuration, credential, credential_reference, model, project_id } = checked.value;
      await operation.run(
        'test',
        () => testProviderConnection({ configuration, credential, credential_reference, model, project_id }),
        {
          serverFields: connectionServerFields(draft, spec),
          accept: (result, isCurrent) => {
            if (!isCurrent()) return;
            if (!result.succeeded) return operation.report(result.detail);
            operation.announce(`Connection succeeded: ${probeSummary(result)}`);
          }
        }
      );
    },
    async submit() {
      const { draft, spec } = form;
      const busy = operation.busy || grant.enrollment.busy;
      if (!canManage() || busy || !draft || !spec) return;
      const checked = validateSubmission(
        queryClient,
        draft,
        spec,
        Boolean(saved.provider || progress?.phase === 'saved')
      );
      if (!operation.check(checked)) return;
      await save(checked.value, draft, connectionServerFields(draft, spec));
    }
  };
}
