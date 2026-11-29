<script lang="ts">
  import { resolve } from '$app/paths';
  import InstallationMark from '#lib/shell/branding/InstallationMark.svelte';
  import { productName, useBranding } from '#lib/shell/branding/api.js';

  const branding = useBranding();
  const name = $derived(branding.data?.name ?? productName);
</script>

<a href={resolve('')} aria-label="{name} home">
  <InstallationMark size={28} />
  <span>{name}</span>
</a>

<style>
  a {
    display: inline-flex;
    min-height: var(--control-height-touch);
    max-width: 100%;
    align-items: center;
    justify-self: center;
    gap: 0.625rem;
    color: var(--foreground);
    font-weight: 600;
    overflow-wrap: anywhere;
  }
</style>
