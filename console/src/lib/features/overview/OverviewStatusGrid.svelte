<script lang="ts">
  import { resolve } from '$app/paths';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import type { Overview } from './api.js';

  const {
    overview,
    activeProviders,
    readyRoutes
  }: {
    overview: CreateQueryResult<Overview>;
    activeProviders: number;
    readyRoutes: number;
  } = $props();

  const stats = $derived([
    {
      label: 'Providers',
      href: resolve('providers'),
      value: activeProviders ? `${activeProviders} active` : 'Not configured'
    },
    {
      label: 'Active routes',
      href: resolve('routes'),
      value: readyRoutes ? `${readyRoutes} active` : 'Awaiting activation'
    }
  ]);
</script>

<section class="metric-grid readiness" aria-label="Gateway readiness">
  {#each stats as stat (stat.label)}
    <article class="metric-card">
      <p>{stat.label}</p>
      <strong>
        {#if overview.isError}
          Unavailable
        {:else if overview.isPending}
          Checking…
        {:else}
          <a href={stat.href}>{stat.value}</a>
        {/if}
      </strong>
    </article>
  {/each}
</section>

<style>
  .readiness {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }

  @media (hover: hover) {
    a:hover {
      text-decoration: underline;
      text-underline-offset: 4px;
    }
  }

  @media (max-width: 40rem) {
    .readiness {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
