<script lang="ts">
  import { resolve } from '$app/paths';
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import type { Build } from '#lib/domain/plugins/api.js';
  import { formatDate } from '#lib/format.js';
  import ManifestTable from './ManifestTable.svelte';
  import PluginPermissionsDrawer from './PluginPermissionsDrawer.svelte';
  import { revokeBuild } from './api.js';
  import type { StageSource } from './stage.js';

  let {
    builds,
    refresh,
    upgrade
  }: { builds: Build[]; refresh: () => Promise<void>; upgrade?: (source: StageSource) => void } = $props();
  const capture = usePrincipalLifetime(() => {});
  const action = useMutation();
  let editing = $state.raw<Build>();
  async function revoke(build: Build) {
    const current = capture();
    const confirmed = await confirmAction({
      title: `Revoke ${build.manifest.name} ${build.manifest.version}?`,
      body: `This permanently revokes build ${build.digest} and stops its active work. Other builds stay approved.`,
      confirmLabel: 'Revoke build',
      danger: true
    });
    if (!confirmed || !current()) return;
    await action.submit(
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

<FormErrorSummary message={action.error} />
{#each builds as build (build.id)}
  {@const manifest = build.manifest}
  {@const count = build.allowed_origins.length}
  <article class="card stack-card">
    <header class="page-actions">
      <h2>{manifest.name} {manifest.version}</h2>
      <StatusBadge label={build.bundle_digest ? 'Container' : 'CLI build'} />
      <StatusBadge
        label={build.egress_mode === 'public_https'
          ? 'Public HTTPS'
          : `Strict allowlist · ${count} ${count === 1 ? 'origin' : 'origins'}`}
        tone={build.egress_mode === 'public_https' ? 'warning' : 'neutral'}
      />
    </header>
    <p>Providers · <code>{manifest.providers.join(', ')}</code></p>
    <Advanced label="Build details">
      <p>Approved {formatDate(build.approved_at)}</p>
      <p>Build SHA-256 <code>{build.digest}</code></p>
      {#if build.bundle_digest}<p>Bundle SHA-256 <code>{build.bundle_digest}</code></p>{/if}
      <ManifestTable {manifest} />
    </Advanced>
    <div class="form-actions">
      <Button onclick={() => (editing = build)}>Permissions</Button>
      <a class="button button-primary" href={resolve('code-mode/accounts')}>Add account</a>
      {#if upgrade}<Button
          onclick={() =>
            upgrade?.(
              manifest.source === 'local'
                ? { kind: 'upload', pi: manifest.pi }
                : { kind: 'source', source: manifest.source, pi: manifest.pi }
            )}
        >
          Upgrade
        </Button>{/if}
      <Button variant="danger" disabled={action.busy} busy={action.key === build.id} onclick={() => revoke(build)}>
        Revoke
      </Button>
    </div>
  </article>
{/each}
{#if editing}<PluginPermissionsDrawer build={editing} {refresh} onClose={() => (editing = undefined)} />{/if}

<style>
  article {
    overflow-wrap: anywhere;
  }
</style>
