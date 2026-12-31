<script lang="ts">
  import { formatInteger } from '#lib/format.js';
  import type { NativeDownload } from './nativeExecution.svelte';

  let { download }: { download: NativeDownload | null } = $props();
</script>

{#if download}
  <a class="button button-secondary" href={download.url} download={download.name}>
    Download file ({formatInteger(download.bytes)} bytes)
  </a>
{/if}
