<script lang="ts">
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import InstallationMark from '#lib/shell/branding/InstallationMark.svelte';
  import { resolve } from '$app/paths';
</script>

<PageTitle title="Page not found" />

<div class="not-found">
  <InstallationMark size={28} />
  <h1 class="page-title">Page not found</h1>
  <p class="muted">This console route does not exist.</p>
  <a class="button button-primary" href={resolve('')}>Go to overview</a>
</div>

<style>
  .not-found {
    display: grid;
    justify-items: center;
    gap: 0.75rem;
    padding-block: 4rem;
    text-align: center;
  }

  a {
    margin-top: 0.75rem;
  }
</style>
