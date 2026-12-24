<script lang="ts">
  import CommandSnippet from '#lib/components/CommandSnippet.svelte';
  import { createQuery } from '@tanstack/svelte-query';
  import Advanced from '#lib/components/Advanced.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import JsonField from '#lib/components/JsonField.svelte';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { resolve } from '$app/paths';
  import { approveBuild } from './api.js';
  import { validateManifest, serverFields } from './manifest.js';
  import ManifestTable from './ManifestTable.svelte';
  import { type Build, type Manifest, activeBuilds, pluginQueries } from '#lib/domain/plugins/api.js';
  let { onApproved }: { onApproved: (build: Build) => void } = $props();
  const builds = createQuery(() => ({ ...pluginQueries.builds(), select: activeBuilds }));
  const approval = useMutation<'manifest'>();
  let draft = $state('');
  let staged = $state.raw<Manifest>();
  const previous = $derived(builds.data?.find((build) => build.manifest.name === staged?.name));

  function edit() {
    staged = undefined;
    approval.dismiss();
  }

  async function submit(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    if (!staged) {
      const checked = validateManifest(draft);
      if (!approval.check(checked)) return focusFormError(form);
      staged = checked.value;
      return;
    }
    const saved = await approval.submit(staged, approveBuild, onApproved, { serverFields });
    if (!saved) {
      if (approval.fieldErrors.manifest) staged = undefined;
      await focusFormError(form);
    }
  }
</script>

<Advanced label="Advanced · Approve a CLI manifest">
  <p>
    Run the command on your runner host. Replace <code>DIR</code> with a new directory for each build. Add
    <code>--pi</code> or <code>--permissions grants.json</code> if needed.
  </p>

  <p>
    Replace <code>SOURCE</code> with <code>npm:package@version</code>, a Git URL pinned to a full commit SHA (<code>
      git+https://github.com/owner/repo#SHA
    </code>) or a local path.
  </p>
  <CommandSnippet value="olp-runner stage --dir DIR --source SOURCE" />

  <QueryView query={builds} loading="Loading provider builds…" keepOnRefreshError>
    <form class="stack" novalidate onsubmit={submit}>
      {#if staged}
        <h3>Review {staged.name}</h3>
        {#if !previous}<p>No active approval for this package.</p>{/if}
        <ManifestTable manifest={staged} previous={previous?.manifest} staged />
      {:else}
        <fieldset disabled={approval.busy}>
          <JsonField
            label="Staged manifest JSON"
            rootType="object"
            rows={5}
            required
            hint="Paste JSON from olp-runner stage."
            template={'{\n  "name": "example-plugin",\n  "version": "1.0.0",\n  "providers": []\n}'}
            bind:value={draft}
            error={approval.fieldErrors.manifest}
          />
        </fieldset>
      {/if}
      <FormErrorSummary message={approval.error} />
      <FormActions
        submit={staged ? 'Approve build' : 'Review build'}
        busy={approval.busy}
        busyLabel="Approving…"
        disabled={builds.isError || builds.isFetching}
        onCancel={staged ? edit : undefined}
        cancelLabel="Edit manifest"
      />
    </form>
  </QueryView>
  <h3>Pair an approved build</h3>
  <p>
    Use the staged DIR, a new account directory NEW and an exported provider ID. Choose one placement and verify the
    build digest before pairing.
  </p>
  <CommandSnippet value="olp-runner pair --dir DIR --account NEW --provider ID --placement paired" />
  <CommandSnippet value="olp-runner pair --dir DIR --account NEW --provider ID --placement managed" />
  <p>Continue in <a href={resolve('code-mode/accounts')}>Code Mode</a> with the pairing JSON.</p>
</Advanced>
