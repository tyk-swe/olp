<script lang="ts">
  import { page } from '$app/state';
  import CatalogPage from '#lib/features/providers/model-catalog/CatalogPage.svelte';
  import BrandLink from '#lib/shell/BrandLink.svelte';
  import BrandingHead from '#lib/shell/branding/BrandingHead.svelte';
  import ThemeToggle from '#lib/shell/theme/ThemeToggle.svelte';
</script>

<BrandingHead />
<div class="public-shell">
  <header>
    <BrandLink />
    <ThemeToggle />
  </header>
  <main><CatalogPage publicProjectId={page.params.projectId} /></main>
</div>

<style>
  .public-shell {
    max-width: var(--page-max);
    margin: 0 auto;
    padding: 1rem 1rem 3rem;
  }

  header {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: var(--space);
    margin-bottom: var(--space-section);
  }

  @media (min-width: 40rem) {
    .public-shell {
      padding-inline: 1.5rem;
    }
  }
</style>
