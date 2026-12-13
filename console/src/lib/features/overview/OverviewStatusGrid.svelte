<script lang="ts">
  import { resolve } from '$app/paths';
  import NavIcon from '#lib/components/NavIcon.svelte';
  import { formatInteger } from '#lib/format.js';
  import type { Overview } from './api.js';

  const { data }: { data: Overview } = $props();

  const stats = $derived([
    {
      label: 'Active providers',
      icon: 'provider',
      href: resolve('providers'),
      value: formatInteger(data.active_providers)
    },
    { label: 'Enabled models', icon: 'model', href: resolve('models'), value: formatInteger(data.enabled_models) },
    { label: 'Active routes', icon: 'route', href: resolve('routes'), value: formatInteger(data.active_routes) },
    { label: 'API key', icon: 'key', href: resolve('keys'), value: data.usable_api_key ? 'Ready' : 'Needed' }
  ] as const);
</script>

<div class="overview-heading">
  <h2>Gateway</h2>
  <a class="action-link" href={resolve('health')}>Health <NavIcon name="arrow" size={14} /></a>
</div>
<ul>
  {#each stats as stat (stat.href)}
    <li>
      <a href={stat.href}>
        <span class="label"><NavIcon name={stat.icon} size={16} /> {stat.label}</span>
        <strong class:ready={stat.icon === 'key' && data.usable_api_key}>{stat.value}</strong>
        <NavIcon name="chevron" size={14} />
      </a>
    </li>
  {/each}
</ul>

<style>
  ul {
    display: grid;
    flex: 1;
    grid-auto-rows: 1fr;
    margin-top: 0.5rem;
  }
  li + li {
    border-top: 1px solid var(--border-hairline);
  }
  li a,
  .label {
    display: flex;
    align-items: center;
    gap: 0.625rem;
  }
  li a {
    min-height: 2.875rem;
    height: 100%;
    padding-inline: 0.375rem;
    margin-inline: -0.375rem;
    border-radius: var(--radius-item);
  }
  .label {
    flex: 1;
    color: var(--foreground-muted);
  }
  .label :global(svg) {
    flex: none;
  }
  strong {
    font-variant-numeric: tabular-nums;
  }
  .ready {
    display: flex;
    align-items: center;
    gap: 0.375rem;
    font-size: var(--text-control-sm);
    font-weight: 500;
  }
  .ready::before {
    content: '';
    width: 0.4375rem;
    height: 0.4375rem;
    border-radius: 50%;
    background: var(--success);
  }
  li a > :global(svg) {
    color: var(--foreground-subtle);
    transform: rotate(-90deg);
  }
  @media (hover: hover) {
    li a:hover {
      background: var(--surface-subtle);
    }
    li a:hover .label {
      color: var(--foreground);
    }
  }
  @media (max-width: 48rem) {
    ul {
      grid-template-columns: repeat(2, minmax(0, 1fr));
      column-gap: 1.25rem;
      margin-top: 0.25rem;
    }
    li:nth-child(2) {
      border: none;
    }
    li a {
      gap: 0.25rem;
      min-height: var(--control-height-touch);
      font-size: var(--text-control-sm);
    }
    li a > :global(svg) {
      display: none;
    }
  }
  @media (max-width: 32rem) {
    .label :global(svg) {
      display: none;
    }
    .label,
    strong {
      overflow-wrap: anywhere;
    }
  }
</style>
