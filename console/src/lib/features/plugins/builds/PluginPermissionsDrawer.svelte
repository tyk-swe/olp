<script lang="ts">
  import Dialog from '#lib/components/Dialog.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import type { Build } from '#lib/domain/plugins/api.js';
  import { updatePermissions } from './api.js';
  import NetworkAccess from './NetworkAccess.svelte';
  import ManifestTable from './ManifestTable.svelte';

  let { build, onClose, refresh }: { build: Build; onClose: () => void; refresh: () => Promise<unknown> } = $props();
  let busy = $state(false);
</script>

<Dialog title="Plugin permissions" placement="side" {busy} canClose={() => !busy} {onClose}>
  {#snippet children(close)}
    <h3>{build.manifest.name} {build.manifest.version}</h3>
    {#if build.bundle_digest}
      <NetworkAccess
        initial={build}
        submit="Save permissions"
        bind:busy
        {refresh}
        onCancel={close}
        send={(body, key) => updatePermissions(build, body, key)}
        onSaved={() => {
          notify('Permissions saved.');
          void refresh();
          onClose();
        }}
      />
    {:else}
      <p>CLI build permissions are fixed when you stage the manifest.</p>
      <ManifestTable manifest={build.manifest} />
    {/if}
  {/snippet}
</Dialog>
