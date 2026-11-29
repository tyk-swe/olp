<script lang="ts">
  import type { Snippet } from 'svelte';
  import BrandLink from '#lib/shell/BrandLink.svelte';
  import BrandingHead from '#lib/shell/branding/BrandingHead.svelte';
  import ThemeToggle from '#lib/shell/theme/ThemeToggle.svelte';

  let { children }: { children: Snippet } = $props();
</script>

<BrandingHead />
<a class="skip-link" href="#setup-content">Skip to setup</a>
<div class="setup-shell">
  <main id="setup-content" tabindex="-1">
    <BrandLink />
    <div>{@render children()}</div>
    <p class="storage-note">
      Prompts and responses are not stored unless you turn on capture.
    </p>
  </main>
  <ThemeToggle />
</div>

<style>
  .setup-shell {
    display: flex;
    min-height: 100dvh;
    flex-direction: column;
    align-items: center;
    gap: 2rem;
    padding: 2rem 1rem 1.5rem;
  }

  main {
    display: grid;
    width: min(100%, 26rem);
    grid-template-columns: minmax(0, 1fr);
    gap: 2rem;
    margin-block: auto;
    outline: none;
  }

  .storage-note {
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    text-align: center;
  }
</style>
