<script lang="ts">
  import { createQuery, useQueryClient } from '@tanstack/svelte-query';
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import CopyButton from '#lib/components/CopyButton.svelte';
  import EmptyState from '#lib/components/EmptyState.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import QueryView from '#lib/components/QueryView.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { formatDate } from '#lib/format.js';
  import { approveBuild, revokeBuild, type Build, type Manifest } from './api';
  import { buildQuery } from './buildKeys';
  import { validateManifest, serverFields } from './manifest';
  import CommunityProviders from './CommunityProviders.svelte';
  import ManifestTable from './ManifestTable.svelte';

  const client = useQueryClient();
  let open = $state(false);
  const builds = createQuery(() => ({ ...buildQuery, enabled: open }));
  const approval = useMutation<'manifest'>();
  const revocation = useMutation();
  let draft = $state('');
  let staged = $state.raw<Manifest>();
  const previous = $derived(builds.data?.find((build) => !build.revoked_at && build.manifest.name === staged?.name));
  const busy = $derived(approval.busy || revocation.busy);

  function edit() {
    staged = undefined;
    approval.dismiss();
  }

  function refresh() {
    return client.invalidateQueries({ queryKey: buildQuery.queryKey });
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
    const saved = await approval.submit(
      staged,
      approveBuild,
      (build) => {
        draft = '';
        edit();
        notify(`Approved ${build.manifest.name}. Pair a runner in Code Mode.`);
        return refresh();
      },
      { serverFields }
    );
    if (!saved) {
      if (approval.fieldErrors.manifest) staged = undefined;
      await focusFormError(form);
    }
  }

  async function revoke(build: Build) {
    if (
      !(await confirmAction({
        title: `Revoke ${build.manifest.name} ${build.manifest.version}?`,
        body: `This permanently revokes build ${build.digest} and stops its active work. Other builds stay approved.`,
        confirmLabel: 'Revoke build',
        danger: true
      }))
    )
      return;
    await revocation.submit(
      build.id,
      revokeBuild,
      () => {
        notify('Provider build revoked.');
        return refresh();
      },
      { key: build.id }
    );
  }
</script>

{#snippet command(value: string)}
  <div class="command"><code class="mono">{value}</code><CopyButton {value} ariaLabel={`Copy ${value}`} /></div>
{/snippet}

<Button class="self-start" aria-expanded={open} disabled={busy} onclick={() => (open = !open)}>
  {open ? 'Hide provider builds' : 'Manage provider builds'}
</Button>
{#if open}
  <h3>Stage a provider</h3>
  <p>
    Run the command on your runner host. Replace <code>DIR</code> with a new directory for each build. Add
    <code>--pi</code> or <code>--permissions grants.json</code> if needed.
  </p>
  <CommunityProviders {command} />
  <Advanced label="Stage from npm, Git or a local path">
    <p>
      Replace <code>SOURCE</code> with <code>npm:package@version</code>, a Git URL pinned to a full commit SHA (<code>
        git+https://github.com/owner/repo#SHA
      </code>) or a local path.
    </p>
    {@render command('olp-runner stage --dir DIR --source SOURCE')}
  </Advanced>

  <QueryView query={builds} loading="Loading provider builds…" keepOnRefreshError>
    <form class="stack" novalidate onsubmit={submit}>
      {#if staged}
        <h3>Review {staged.name}</h3>
        {#if !previous}<p>No active approval for this package.</p>{/if}
        <ManifestTable manifest={staged} previous={previous?.manifest} staged />
        <p>Approval allows this exact build and its grants. Existing builds and runners stay in place.</p>
      {:else}
        <fieldset disabled={busy}>
          <TextareaField
            label="Staged manifest JSON"
            rows={5}
            required
            spellcheck={false}
            hint="Paste only the JSON printed by olp-runner stage. Keep credentials and account settings out."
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
        disabled={revocation.busy || builds.isError || builds.isFetching}
        onCancel={staged ? edit : undefined}
        cancelLabel="Edit manifest"
      />
    </form>

    <h3>Provider builds</h3>
    <FormErrorSummary message={revocation.error} />
    {#each builds.data ?? [] as build (build.id)}
      <Advanced
        label={`${build.manifest.name} ${build.manifest.version} · ${build.revoked_at ? 'Revoked' : 'Approved'} · ${build.digest.slice(0, 12)}`}
      >
        <p>Approved {formatDate(build.approved_at)} · Build SHA-256 <code class="mono">{build.digest}</code></p>
        <ManifestTable manifest={build.manifest} />
        {#if build.revoked_at}
          <p>Revoked {formatDate(build.revoked_at)}</p>
        {:else}
          <Button
            class="self-start"
            variant="danger"
            disabled={busy}
            busy={revocation.key === build.id}
            onclick={() => revoke(build)}
          >
            Revoke build
          </Button>
        {/if}
      </Advanced>
    {:else}
      <EmptyState title="No provider builds yet">Review a staged manifest to approve the first build.</EmptyState>
    {/each}
  </QueryView>

  <h3>Pair an approved build</h3>
  <p>
    Use the staged DIR, a new account directory NEW and an exported provider ID. Choose one placement and verify the
    build digest before pairing.
  </p>
  {@render command('olp-runner pair --dir DIR --account NEW --provider ID --placement paired')}
  {@render command('olp-runner pair --dir DIR --account NEW --provider ID --placement managed')}
  <p>Continue in <a href="/code-mode/accounts">Code Mode</a> with the pairing JSON.</p>
{/if}

<style>
  .command {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: var(--space);
  }
  code,
  h3 {
    overflow-wrap: anywhere;
  }
</style>
