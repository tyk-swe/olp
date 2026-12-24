<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { guardUnsavedChanges } from '#lib/editing/unsavedChanges.js';
  import { formProblem } from '#lib/editing/validation.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { useQueryClient } from '@tanstack/svelte-query';
  import { errorMessage } from '#lib/management/http.js';
  import { brandingKey, useBranding, type Branding } from '#lib/shell/branding/api.js';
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
  let saved = $state.raw<{ name: string; logo: string; accent: string } | null>(null);
  const saveAction = useAction();
  const readAction = useAction();
  const busy = $derived(saveAction.busy || readAction.busy);
  const error = $derived(saveAction.error || readAction.error);
  const canUpdateBranding = $derived(access.allows('PUT /api/v1/branding'));
  const editable = $derived(canUpdateBranding && !busy && !!etag);
  const dirty = $derived(saved !== null && (name !== saved.name || logo !== saved.logo || accent !== saved.accent));

  guardUnsavedChanges(() => dirty);

  function load(branding: Branding) {
    name = branding.name;
    logo = branding.logo;
    accent = branding.accent;
    etag = branding.etag;
    saved = { name: branding.name, logo: branding.logo, accent: branding.accent };
  }

  $effect(() => {
    if (identity.data && !etag) load(identity.data);
  });

  async function chooseLogo(file?: File) {
    saveAction.dismiss();
    readAction.dismiss();
    if (!file) return;
    if (!['image/png', 'image/jpeg'].includes(file.type) || file.size > 65536) {
      readAction.check(formProblem('Choose a PNG or JPEG logo of at most 64 KiB.'));
      return;
    }
    await readAction.run(
      () =>
        new Promise<string>((resolve, reject) => {
          const reader = new FileReader();
          reader.onload = () => resolve(String(reader.result));
          reader.onerror = () => reject(new Error('The logo could not be read.'));
          reader.readAsDataURL(file);
        }),
      (value) => {
        logo = value;
      },
      { key: 'read', failure: (cause) => errorMessage(cause) }
    );
  }

  async function reload() {
    const result = await identity.refetch();
    if (!result.isSuccess) return;
    load(result.data);
    saveAction.dismiss();
    readAction.dismiss();
  }

  function normalizeAccent(raw: string): string | null {
    const trimmed = raw.trim();
    if (!trimmed) return '';
    const hex = trimmed.startsWith('#') ? trimmed.slice(1) : trimmed;
    if (/^[0-9a-fA-F]{3}$/.test(hex)) {
      return `#${hex[0]}${hex[0]}${hex[1]}${hex[1]}${hex[2]}${hex[2]}`.toLowerCase();
    }
    if (/^[0-9a-fA-F]{6}$/.test(hex)) {
      return `#${hex}`.toLowerCase();
    }
    return null;
  }

  async function save(event: SubmitEvent) {
    event.preventDefault();
    readAction.dismiss();
    const trimmedName = name.trim();
    if (!trimmedName || [...trimmedName].length > 100) {
      saveAction.check(formProblem('Use an installation name of 1–100 characters.'));
      return;
    }
    const normalizedAccent = normalizeAccent(accent);
    if (normalizedAccent === null) {
      saveAction.check(formProblem('Enter a 3- or 6-digit hex brand color, or leave it blank for the default.'));
      return;
    }
    await saveAction.run(
      () => updateBranding({ name: trimmedName, logo, accent: normalizedAccent }, etag),
      (updated) => {
        queryClient.setQueryData(brandingKey, updated);
        load(updated);
        notify('Installation branding saved.');
      },
      { key: 'save', failure: (cause) => errorMessage(cause) }
    );
  }
</script>

<section class="card stack-card" aria-labelledby="branding-title">
  <h2 id="branding-title">Installation identity</h2>
  <QueryError query={identity} onRetry={reload} />
  <FormErrorSummary message={error} />

  {#if identity.isPending}
    <Skeleton label="Loading installation identity…" rows={3} />
  {:else}
    <form novalidate class="stack" onsubmit={save}>
      <InputField label="Installation name" required disabled={!editable} bind:value={name} />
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
        <small id="branding-logo-help">PNG or JPEG, max 64 KiB, 512 × 512 px.</small>
      </div>
      {#if logo}<img class="logo-preview" src={logo} alt="Installation logo preview" />{/if}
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
          disabled={!editable}
        />
        <Button variant="quiet" small onclick={() => (accent = '')} disabled={!accent || !editable}>
          Use default color
        </Button>
      </fieldset>
      <p class="section-help" id="branding-color-help">Needs 4.5:1 contrast with white.</p>
      <FormActions submit={canUpdateBranding ? 'Save identity' : undefined} busyLabel="Saving…" {busy} disabled={!etag}>
        <Button variant="quiet" busy={false} onclick={() => (logo = '')} disabled={!logo || !canUpdateBranding || busy}>
          Use default logo
        </Button>
        <Button variant="quiet" busy={identity.isFetching} onclick={reload} disabled={busy}>Reload identity</Button>
      </FormActions>
    </form>
  {/if}
</section>

<style>
  form {
    max-width: 40rem;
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
