<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import { pluginQueries, registryByPackage } from '#lib/domain/plugins/api.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import Advanced from '#lib/components/Advanced.svelte';
  import FormRequiredLegend from '#lib/components/FormRequiredLegend.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import JsonField from '#lib/components/JsonField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import { registerFormDialogGuard } from '#lib/components/FormDialog.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import { connectToken, launchRunner, type ConnectToken } from './api.js';
  import { availableBuilds, buildOptions, launchFields, validateLaunch, type LaunchDraft } from './drafts.js';

  let {
    projectId,
    managed,
    initialBuild = '',
    busy = $bindable(false),
    onLaunch,
    onToken
  }: {
    projectId: string;
    managed: boolean;
    initialBuild?: string;
    busy?: boolean;
    onLaunch: (id: string) => void;
    onToken?: (token: ConnectToken) => void;
  } = $props();
  const access = useRole();
  const canList = $derived(access.allows('GET /api/v1/code/plugin-builds'));
  const builds = createQuery(() => ({ ...pluginQueries.builds(), enabled: canList }));
  const choices = $derived(availableBuilds(builds.data ?? [], managed));
  const registry = createQuery(() => ({
    ...pluginQueries.registry(),
    enabled: canList && choices.some((build) => build.community_package),
    select: registryByPackage
  }));
  const defaultBuildId = $derived(initialBuild || (choices.length === 1 ? choices[0].id : ''));
  let buildId = $derived(defaultBuildId);
  const providers = $derived(choices.find((build) => build.id === buildId)?.manifest.providers ?? []);
  const defaultProvider = $derived(providers.length === 1 ? providers[0] : '');
  let provider = $derived(defaultProvider);
  const defaultName = $derived(provider.slice(0, 100));
  let name = $derived(defaultName);
  let options = $state('');
  let submitted = $state(false);
  const action = useMutation<keyof LaunchDraft>();
  const dirty = $derived(
    !submitted &&
      (buildId !== defaultBuildId ||
        provider !== defaultProvider ||
        name !== defaultName ||
        (managed && options !== ''))
  );
  registerFormDialogGuard({ dirty: () => dirty, busy: () => action.busy });
  $effect(() => {
    busy = action.busy;
  });
  async function submit(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    const checked = validateLaunch(
      projectId,
      { buildId, provider, name, options: managed ? options : '' },
      canList ? choices : undefined
    );
    if (!action.check(checked)) return focusFormError(form);
    const feedback = { serverFields: launchFields };
    const accepted = managed
      ? await action.submit(
          checked.value,
          launchRunner,
          ({ id }) => {
            submitted = true;
            onLaunch(id);
          },
          feedback
        )
      : await action.submit(
          checked.value,
          connectToken,
          (value) => {
            submitted = true;
            onToken?.(value);
          },
          feedback
        );
    if (!accepted) await focusFormError(form);
  }
</script>

<form class="stack" novalidate onsubmit={submit}>
  <FormRequiredLegend />
  <fieldset disabled={action.busy} class="stack">
    {#if canList}
      <QueryView query={builds} loading="Loading approved builds…" compact>
        {#if choices.length}
          <SelectField
            label="Approved build"
            options={buildOptions(choices, registry.data)}
            placeholder="Choose a build"
            bind:value={buildId}
            error={action.fieldErrors.buildId}
          />
          <SelectField
            label="Provider"
            options={providers.map((value) => ({ value, label: value }))}
            placeholder="Choose a provider"
            bind:value={provider}
            error={action.fieldErrors.provider}
          />
        {:else}
          <p>{managed ? 'No approved container builds yet.' : 'No approved builds yet.'}</p>
        {/if}
      </QueryView>
    {:else}
      <InputField
        label="Approved build ID"
        hint="Ask an owner for the build ID and provider."
        bind:value={buildId}
        error={action.fieldErrors.buildId}
      />
      <InputField label="Provider" bind:value={provider} error={action.fieldErrors.provider} />
    {/if}
    <InputField label="Account name" required maxlength={100} bind:value={name} error={action.fieldErrors.name} />
    {#if managed}
      <Advanced label="Options" open={!!action.fieldErrors.options}>
        <JsonField
          label="Options JSON"
          rootType="object"
          hint="Optional. Enter a JSON object without credentials."
          template={'{\n  "timeout_ms": 30000\n}'}
          rows={3}
          bind:value={options}
          error={action.fieldErrors.options}
        />
      </Advanced>
    {/if}
  </fieldset>
  <FormErrorSummary message={action.error} />
  <FormActions
    submit={managed ? 'Launch & Connect' : 'Generate connect command'}
    busyLabel={managed ? 'Launching…' : 'Generating…'}
    busy={action.busy}
    disabled={canList && !choices.length}
  />
</form>
