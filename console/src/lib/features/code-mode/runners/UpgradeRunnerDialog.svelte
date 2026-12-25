<script lang="ts">
  import { resolve } from '$app/paths';
  import Callout from '#lib/components/Callout.svelte';
  import { createQuery } from '@tanstack/svelte-query';
  import { pluginQueries } from '#lib/domain/plugins/api.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import Advanced from '#lib/components/Advanced.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import JsonField from '#lib/components/JsonField.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import { upgradeRunner, type Runner, type UpgradeResult } from './api.js';
  import { upgrades, buildOptions, upgradeFields, validateUpgrade } from './drafts.js';
  let { runner, refresh, onClose }: { runner: Runner; refresh: () => Promise<unknown>; onClose: () => void } = $props();
  const builds = createQuery(pluginQueries.builds);
  const choices = $derived(upgrades(builds.data ?? [], runner));
  const action = useMutation<'buildId' | 'options'>();
  const draft = $state({ buildId: '', options: '' });
  let clearOptions = $state(false);
  let affectedRoutes = $state<UpgradeResult['affected_routes']>();
  const dirty = $derived(!affectedRoutes && (draft.buildId !== '' || clearOptions || draft.options !== ''));
  async function submit(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    const checked = validateUpgrade({ buildId: draft.buildId, options: clearOptions ? '{}' : draft.options }, choices);
    if (!action.check(checked)) return focusFormError(form);
    if (
      !(await action.submit(
        checked.value,
        (body, key) => upgradeRunner(runner.id, body, key),
        (result) => {
          draft.buildId = '';
          draft.options = '';
          clearOptions = false;
          void refresh();
          if (result.republish_required) affectedRoutes = result.affected_routes;
          else onClose();
        },
        { serverFields: upgradeFields }
      ))
    )
      await focusFormError(form);
  }
</script>

<FormDialog
  title={`Upgrade ${runner.name}`}
  placement="side"
  busy={action.busy}
  {dirty}
  canClose={() => !action.busy}
  {onClose}
>
  {#snippet children(close)}
    {#if affectedRoutes}
      <Callout tone="warning" title="Runner upgraded">
        Republish these routes in <a href={resolve('code-mode')}>Code Mode routes</a> before inference can resume on
        them.
        <ul>
          {#each affectedRoutes as route (route.id)}
            <li><code>{route.slug}</code></li>
          {/each}
        </ul>
      </Callout>
    {:else}
      <QueryView query={builds} loading="Loading compatible builds…">
        <form class="stack" novalidate onsubmit={submit}>
          <fieldset class="stack" disabled={action.busy}>
            <p>Saving restarts this runner and keeps the account in its pools.</p>
            <SelectField
              label="Approved build"
              placeholder={`Keep ${runner.package_name}@${runner.version}`}
              options={buildOptions(choices)}
              bind:value={draft.buildId}
              error={action.fieldErrors.buildId}
            />
            <Advanced label="Options" open={Boolean(action.fieldErrors.options)}>
              <CheckField label="Clear existing options" bind:checked={clearOptions} />
              <JsonField
                label="Options JSON"
                rootType="object"
                rows={4}
                hint="Leave blank to keep current options, or check Clear existing options above."
                template={'{\n  "timeout_ms": 30000\n}'}
                disabled={clearOptions}
                bind:value={draft.options}
                error={action.fieldErrors.options}
              />
            </Advanced>
          </fieldset>
          <FormErrorSummary message={action.error} />
          <FormActions submit="Upgrade & restart" busyLabel="Upgrading…" busy={action.busy} onCancel={close} />
        </form>
      </QueryView>
    {/if}
  {/snippet}
</FormDialog>
