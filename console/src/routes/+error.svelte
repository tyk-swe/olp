<script lang="ts">
  import { resolve } from '$app/paths';
  import { page } from '$app/state';
  import BrandLink from '#lib/shell/BrandLink.svelte';
  import BrandingHead from '#lib/shell/branding/BrandingHead.svelte';
  import ThemeToggle from '#lib/shell/theme/ThemeToggle.svelte';
</script>

<BrandingHead />
<div class="error-shell">
  <main>
    <BrandLink />
    <h1 class="page-title">This page could not be loaded.</h1>
    <p class="muted">Error {page.status}</p>
    <p class="muted">
      The page may have changed during a deployment. Reload to fetch the current
      console, or return to the overview.
    </p>
    <div class="actions">
      <button
        class="button button-primary"
        type="button"
        onclick={() => window.location.reload()}
      >
        Reload page
      </button>
      <a class="button button-secondary" href={resolve('')}>
        Return to overview
      </a>
    </div>
  </main>
  <ThemeToggle />
</div>

<style>
  .error-shell {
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
    gap: 0.75rem;
    margin-block: auto;
    text-align: center;
  }

  h1 {
    margin-top: 1.25rem;
  }

  .actions {
    display: flex;
    flex-wrap: wrap;
    justify-content: center;
    gap: 0.5rem;
    margin-top: 0.75rem;
  }
</style>
