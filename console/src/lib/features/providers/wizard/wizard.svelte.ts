import { useRole } from '#lib/session/useRole.svelte.js';
import { useWizardActivation } from './activation.svelte';
import { useWizardConnection } from './connection.svelte';
import { useConnectionDraft } from './connectionDraft.svelte';
import { useWizardModels } from './models.svelte';
import { useWizardOperation } from './operation.svelte';
import { useSavedProvider } from './savedProvider.svelte';

export function useProviderWizard(copyFrom: string | null) {
  const access = useRole();
  const canManage = $derived(access.allows('POST /api/v1/providers'));
  let step = $state<1 | 2>(1);
  let complete = $state(false);
  const operation = useWizardOperation(() => canManage && !connection.grant.busy);
  const saved = useSavedProvider();
  const models = useWizardModels(operation, saved, () => {
    step = 2;
  });
  const activation = useWizardActivation(
    operation,
    saved,
    () => models.selection,
    () => {
      complete = true;
    }
  );
  const form = useConnectionDraft(operation, copyFrom, () => !saved.id && !connection.started);
  const connection = useWizardConnection({
    operation,
    saved,
    form,
    canManage: () => canManage,
    startModels: models.start
  });
  const busy = $derived(operation.busy || connection.grant.busy);
  return {
    operation,
    saved,
    form,
    connection,
    models,
    activation,
    get canPublish() {
      return access.allows('POST /api/v1/routes');
    },
    get canManage() {
      return canManage;
    },
    get busy() {
      return busy;
    },
    get step() {
      return step;
    },
    get complete() {
      return complete;
    },
    async reload() {
      await operation.run('reload', async (isCurrent) => {
        await saved.refetch();
        if (isCurrent()) {
          activation.retire();
          operation.resolveConflict();
        }
      });
    },
    goBack() {
      if (busy || !saved.provider) return;
      activation.retire();
      operation.resolveConflict();
      operation.clearFeedback();
      form.restore(saved.provider);
      step = 1;
    }
  };
}
