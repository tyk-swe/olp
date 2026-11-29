<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { readResult } from '#lib/editing/result.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useQueryClient } from '@tanstack/svelte-query';
  import { errorMessage } from '#lib/management/http.js';
  import {
    brandingKey,
    useBranding,
    type Branding
  } from '#lib/shell/branding/api.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { updateBranding } from './api.js';

  const defaultAccent = '#000000';
  const access = useRole();
  const queryClient = useQueryClient();
  const identity = useBranding();
  let name = $state('');
  let logo = $state('');
  let accent = $state('');
  let etag = $state('');
  const saveAction = useAction();
  let reading = $state(false);
  const busy = $derived(saveAction.busy || reading);
  let error = $state('');
  const editable = $derived(access.can('settings.update') && !busy && !!etag);

  function load(branding: Branding) {
    name = branding.name;
    logo = branding.logo;
    accent = branding.accent;
    etag = branding.etag;
  }

  $effect(() => {
    if (identity.data && !etag) load(identity.data);
  });

  async function chooseLogo(file?: File) {
    error = '';
    if (!file) return;
    if (!['image/png', 'image/jpeg'].includes(file.type) || file.size > 65536) {
      error = 'Choose a PNG or JPEG logo of at most 64 KiB.';
      return;
    }
    reading = true;
    const result = await readResult(
      () =>
        new Promise<string>((resolve, reject) => {
          const reader = new FileReader();
          reader.onload = () => resolve(String(reader.result));
          reader.onerror = () =>
            reject(new Error('The logo could not be read.'));
          reader.readAsDataURL(file);
        })
    );
    reading = false;
    if (!result.ok) error = errorMessage(result.error);
    else logo = result.value;
  }

  async function reload() {
    const result = await identity.refetch();
    if (result.data) {
      load(result.data);
      error = '';
    }
  }

  async function save(event: SubmitEvent) {
    event.preventDefault();
    error = '';
    await saveAction.run(
      () => updateBranding({ name, logo, accent }, etag),
      (updated, current) => {
        if (!current()) return;
        queryClient.setQueryData(brandingKey, updated);
        load(updated);
        notify('Installation branding saved.');
      },
      { key: 'save', failure: (cause) => errorMessage(cause) }
    );
    error = saveAction.error;
  }
</script>

<section class="card stack-card" aria-labelledby="branding-title">
  <h2 id="branding-title">Installation identity</h2>
  <p class="section-help">
    The name, logo and brand color appear on the sign-in page, in browser tabs
    and across the console. Images stay in this installation.
  </p>
  {#if identity.isError}<Callout tone="danger">
      {errorMessage(identity.error)}
    </Callout>{/if}
  {#if error}<p class="inline-problem" role="alert">{error}</p>{/if}

  {#if identity.isPending}
    <Skeleton label="Loading installation identity…" rows={3} />
  {:else}
    <form onsubmit={save}>
      <label class="form-field">
        Installation name<input
          bind:value={name}
          maxlength="100"
          required
          disabled={!editable}
        />
      </label>
      <div class="form-field">
        <label for="branding-logo">Logo</label>
        <input
          id="branding-logo"
          type="file"
          accept="image/png,image/jpeg"
          aria-describedby="branding-logo-help"
          onchange={(event) => chooseLogo(event.currentTarget.files?.[0])}
          disabled={!editable}
        />
        <small id="branding-logo-help">
          PNG or JPEG, at most 64 KiB and 512 × 512 pixels. Leave the logo empty
          to use the default brand mark.
        </small>
      </div>
      {#if logo}<img
          class="logo-preview"
          src={logo}
          alt="Installation logo preview"
        />{/if}
      <fieldset class="accent">
        <legend>Brand color</legend>
        <input
          type="color"
          aria-label="Brand color picker"
          value={accent || defaultAccent}
          oninput={(event) => (accent = event.currentTarget.value)}
          disabled={!editable}
        />
        <input
          class="hex"
          aria-label="Brand color hex"
          aria-describedby="branding-color-help"
          bind:value={accent}
          placeholder="Default"
          pattern={'#[0-9a-fA-F]{6}'}
          maxlength="7"
          disabled={!editable}
        />
        <button
          class="button button-quiet button-sm"
          type="button"
          onclick={() => (accent = '')}
          disabled={!accent || !editable}
        >
          Use default color
        </button>
      </fieldset>
      <p class="section-help" id="branding-color-help">
        Primary buttons, focus rings and charts use this color. White text sits
        on it, so it needs 4.5:1 contrast against white.
      </p>
      <div class="form-actions">
        {#if access.can('settings.update')}<button
            class="button button-primary"
            disabled={busy || !etag}
            aria-busy={busy}
          >
            {busy ? 'Saving…' : 'Save identity'}
          </button>{/if}
        <button
          class="button button-quiet"
          type="button"
          onclick={() => (logo = '')}
          disabled={!logo || !access.can('settings.update') || busy}
        >
          Use default logo
        </button>
        <button
          class="button button-quiet"
          type="button"
          onclick={reload}
          disabled={busy}
        >
          Reload identity
        </button>
      </div>
    </form>
  {/if}
</section>

<style>
  form {
    display: grid;
    max-width: 40rem;
    gap: var(--space);
  }

  .logo-preview {
    width: 4rem;
    height: 4rem;
    border-radius: var(--radius-item);
    object-fit: contain;
  }

  .accent {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: var(--space-tight);
    margin: 0;
    padding: 0;
    border: 0;
  }

  .accent legend {
    margin-bottom: 0.375rem;
    padding: 0;
    font-weight: 500;
  }

  .accent .hex {
    width: 8rem;
  }
</style>
