<script lang="ts">
  import { resolve } from '$app/paths';
  import { page } from '$app/state';
  import Button from '#lib/components/Button.svelte';
  import BrandLink from '#lib/shell/BrandLink.svelte';
  import BrandingHead from '#lib/shell/branding/BrandingHead.svelte';
  import PageTitle from '#lib/shell/branding/PageTitle.svelte';
  import ThemeToggle from '#lib/shell/theme/ThemeToggle.svelte';

  function sanitizeMessage(raw: string | undefined): string {
    if (!raw) return '';
    const firstLine = raw
      .split(/\r?\n/)
      .map((line) => line.trim())
      .find(Boolean);
    if (!firstLine) return '';
    if (/^at\s+\S+/i.test(firstLine)) return '';
    return firstLine;
  }

  type ErrorPresentation = {
    statusLabel: string;
    title: string;
    description: string;
    kind: 'auth' | 'forbidden' | 'not-found' | 'server' | 'network' | 'unknown';
  };

  function describeError(status: number | undefined): ErrorPresentation {
    if (status === 401) {
      return {
        statusLabel: 'Error 401',
        title: 'Your session has expired.',
        description: 'Sign in again to continue using the console.',
        kind: 'auth'
      };
    }
    if (status === 403) {
      return {
        statusLabel: 'Error 403',
        title: 'You do not have access to this page.',
        description:
          'Your current role does not permit viewing this section. Return to the overview or contact an administrator if you need access.',
        kind: 'forbidden'
      };
    }
    if (status === 404) {
      return {
        statusLabel: 'Error 404',
        title: 'Page not found.',
        description: 'The requested console page does not exist or may have moved.',
        kind: 'not-found'
      };
    }
    if (typeof status === 'number' && status >= 500 && status < 600) {
      return {
        statusLabel: `Error ${status}`,
        title: 'The console encountered a server error.',
        description:
          'A temporary service issue prevented this page from loading. Reload to try again, or return to the overview.',
        kind: 'server'
      };
    }
    if (!status || status === 0) {
      return {
        statusLabel: 'Network error',
        title: 'Unable to connect to the console.',
        description: 'Check your network connection and reload the page, or return to the overview.',
        kind: 'network'
      };
    }
    return {
      statusLabel: `Error ${status}`,
      title: 'This page could not be loaded.',
      description:
        'An unexpected error prevented this page from loading. Reload to try again, or return to the overview.',
      kind: 'unknown'
    };
  }

  const presentation = $derived(describeError(page.status));
  const detail = $derived(sanitizeMessage(page.error?.message));
</script>

<BrandingHead />
<PageTitle title={presentation.statusLabel} />
<div class="error-shell">
  <main>
    <BrandLink />
    <h1 class="page-title">{presentation.title}</h1>
    <p class="muted">{presentation.statusLabel}</p>
    <p class="muted">{presentation.description}</p>
    {#if detail}
      <p class="error-detail" role="alert">{detail}</p>
    {/if}
    <div class="actions">
      {#if presentation.kind === 'auth'}
        <a class="button button-primary" href={resolve('login')}>Sign in</a>
        <a class="button button-secondary" href={resolve('')}>Return to overview</a>
      {:else if presentation.kind === 'forbidden'}
        <a class="button button-primary" href={resolve('')}>Return to overview</a>
        <Button onclick={() => window.location.reload()}>Reload page</Button>
      {:else if presentation.kind === 'not-found'}
        <a class="button button-primary" href={resolve('')}>Return to overview</a>
        <Button onclick={() => window.history.back()}>Go back</Button>
      {:else}
        <Button variant="primary" onclick={() => window.location.reload()}>Reload page</Button>
        <a class="button button-secondary" href={resolve('')}>Return to overview</a>
      {/if}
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

  .error-detail {
    margin: 0.25rem 0 0;
    padding: 0.5rem 0.75rem;
    border-radius: var(--radius-field);
    background: var(--danger-soft);
    color: var(--danger);
    font-size: var(--text-body-sm);
    overflow-wrap: anywhere;
  }

  .actions {
    display: flex;
    flex-wrap: wrap;
    justify-content: center;
    gap: 0.5rem;
    margin-top: 0.75rem;
  }
</style>
