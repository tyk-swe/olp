<script lang="ts">
  import { resolve } from '$app/paths';
  import Button from '#lib/components/Button.svelte';
  import type { Build } from '#lib/domain/plugins/api.js';

  let { build, onAddAccount }: { build: Build; onAddAccount?: (build: Build) => void } = $props();
</script>

{#if onAddAccount}
  <Button small onclick={() => onAddAccount?.(build)}>Add account</Button>
{:else}
  <a
    class="button button-secondary button-sm"
    href={`${resolve('code-mode/accounts')}?panel=runners&build=${encodeURIComponent(build.id)}${build.bundle_digest ? '' : '&placement=paired'}`}
  >
    Add account
  </a>
{/if}
