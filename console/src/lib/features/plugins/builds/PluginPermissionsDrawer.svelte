<script lang="ts">
  import FormDialog from '#lib/components/FormDialog.svelte';
  import { notify } from '#lib/components/toasts.svelte.js';
  import type { Build } from '#lib/domain/plugins/api.js';
  import { updatePermissions } from './api.js';
  import NetworkAccess from './NetworkAccess.svelte';
  import ManifestTable from './ManifestTable.svelte';

  let { build, onClose, refresh }: { build: Build; onClose: () => void; refresh: () => Promise<unknown> } = $props();
</script>

<FormDialog title="Plugin permissions" placement="side" busy={false} dirty={false} {onClose}>
  {#snippet children(close)}
    <h3>{build.manifest.name} {build.manifest.version}</h3>
    {#if build.bundle_digest}
      <NetworkAccess
        initial={build}
        submit="Save permissions"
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
</FormDialog>
