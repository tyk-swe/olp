<script lang="ts">
  import AddAccount from './AddAccount.svelte';
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import ProviderSummary from '#lib/domain/plugins/ProviderSummary.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import { confirmAction } from '#lib/components/confirm.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { usePrincipalLifetime } from '#lib/editing/mutationIntent.svelte.js';
  import type { Build, RegistryItem } from '#lib/domain/plugins/api.js';
  import { formatDate } from '#lib/format.js';
  import ManifestTable from './ManifestTable.svelte';
  import PluginPermissionsDrawer from './PluginPermissionsDrawer.svelte';
  import { revokeBuild } from './api.js';
  import type { StageSource } from './stage.js';

  let {
    builds,
    packages,
    onAddAccount,
    refresh,
    upgrade
  }: {
    builds: Build[];
    packages?: ReadonlyMap<string, RegistryItem>;
    onAddAccount?: (build: Build) => void;
    refresh: () => Promise<void>;
    upgrade?: (source: StageSource) => void;
  } = $props();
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
  {@const source = build.community_package ? `community:${build.community_package}` : manifest.source}
  {@const count = build.allowed_origins.length}
  {@const item = packages?.get(build.community_package ?? '')}
  <article>
    <header>
      <ProviderSummary
        name={`${item?.name ?? manifest.name} ${manifest.version}`.trim()}
        description={item?.description}
      >
        {manifest.providers.join(', ')} ·
        {#if !build.bundle_digest}CLI build
        {:else if build.egress_mode === 'public_https'}<strong>Public HTTPS</strong>
        {:else}Strict allowlist · {count} {count === 1 ? 'origin' : 'origins'}{/if}
      </ProviderSummary>
      {#if !onAddAccount}<Button
          small
          srContext={`for ${item?.name ?? manifest.name}`}
          onclick={() => (editing = build)}
        >
          Permissions
        </Button>{/if}
      {#if !onAddAccount || build.bundle_digest}<AddAccount {build} {onAddAccount} />{/if}
    </header>
    <Advanced label="Build details" defer={false}>
      {#if onAddAccount}<Button
          small
          class="self-start"
          srContext={`for ${item?.name ?? manifest.name}`}
          onclick={() => (editing = build)}
        >
          Permissions
        </Button>{/if}
      <p>Approved {formatDate(build.approved_at)}</p>
      <p>Build SHA-256 <code>{build.digest}</code></p>
      {#if build.bundle_digest}<p>Bundle SHA-256 <code>{build.bundle_digest}</code></p>{/if}
      <ManifestTable {manifest} />
      <div class="form-actions">
        {#if upgrade}<Button
            srContext={item?.name ?? manifest.name}
            onclick={() =>
              upgrade?.(
                source === 'local' ? { kind: 'upload', pi: manifest.pi } : { kind: 'source', source, pi: manifest.pi }
              )}
          >
            Upgrade
          </Button>{/if}
        <Button
          variant="danger"
          disabled={action.busy}
          busy={action.key === build.id}
          srContext={item?.name ?? manifest.name}
          onclick={() => revoke(build)}
        >
          Revoke
        </Button>
      </div>
    </Advanced>
  </article>
{/each}
{#if editing}<PluginPermissionsDrawer build={editing} {refresh} onClose={() => (editing = undefined)} />{/if}

<style>
  article {
    overflow-wrap: anywhere;
  }
  header {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 0.75rem;
    padding-bottom: 0.75rem;
  }
</style>
