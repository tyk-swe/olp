<script lang="ts">
  import PageHeader from '#lib/components/PageHeader.svelte';
  import { resolve } from '$app/paths';
  import { useRole } from '#lib/session/useRole.svelte.js';
  const access = useRole();
</script>

<PageHeader
  title="Overview"
  description="The gateway isn’t connected yet, so only account and access tools are available."
/>
<div class="controls">
  {#if access.allows('GET /api/v1/users')}
    <a class="card" href={resolve('members')}>
      <h2>Members</h2>
      <p>Invite people, change their role, and see who’s signed in.</p>
    </a>
  {/if}

  {#if access.allows('GET /api/v1/api-keys')}
    <a class="card" href={resolve('keys')}>
      <h2>API keys</h2>
      <p>Create keys for your apps, limit what they can do, and revoke them.</p>
    </a>
  {/if}

  <a class="card" href={resolve('settings/profile')}>
    <h2>Your profile</h2>
    <p>Your name, password, linked sign-ins, and sessions.</p>
  </a>

  {#if access.allows('GET /api/v1/settings')}
    <a class="card" href={resolve('settings')}>
      <h2>Installation settings</h2>
      <p>Sign-in rules, data retention, and installation defaults.</p>
    </a>
  {/if}

  {#if access.allows('GET /api/v1/audit')}
    <a class="card" href={resolve('audit')}>
      <h2>Audit log</h2>
      <p>Who changed what, and when.</p>
    </a>
  {/if}
</div>

<style>
  .controls {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 20rem), 1fr));
    gap: var(--space);
  }

  a {
    padding: var(--pad-card);
  }

  p {
    margin-top: 0.375rem;
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
  }

  @media (hover: hover) {
    a:hover {
      border-color: var(--border-strong);
    }
  }
</style>
