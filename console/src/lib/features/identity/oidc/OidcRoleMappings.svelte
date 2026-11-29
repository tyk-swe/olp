<script lang="ts">
  import FormField from '#lib/components/FormField.svelte';
  import ReadOnlyNote from '#lib/components/ReadOnlyNote.svelte';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import type { OidcField } from './oidcDraft';

  let {
    emailMappings = $bindable(''),
    groupMappings = $bindable(''),
    canManage,
    oidcEnabled,
    busy,
    busyKey,
    errors,
    onLinkIdentity
  }: {
    emailMappings: string;
    groupMappings: string;
    canManage: boolean;
    oidcEnabled: boolean;
    busy: boolean;
    busyKey: string;
    errors: FieldErrors<OidcField>;
    onLinkIdentity: () => void;
  } = $props();
</script>

<section class="card stack-card" aria-labelledby="mapping-heading">
  <h2 id="mapping-heading">Roles from your identity provider</h2>
  <p class="section-help">
    One mapping per line in <code>claim-value=role</code> form. Email mappings take
    precedence over group mappings and the default.
  </p>
  <FormField label="Email mappings" error={errors.emailMappings}>
    {#snippet control(attributes)}
      <textarea
        {...attributes}
        class="mono"
        bind:value={emailMappings}
        disabled={!canManage}
        placeholder="owner@example.com=owner"></textarea>
    {/snippet}
  </FormField>
  <FormField label="Group mappings" error={errors.groupMappings}>
    {#snippet control(attributes)}
      <textarea
        {...attributes}
        class="mono"
        bind:value={groupMappings}
        disabled={!canManage}
        placeholder="platform-team=operator"></textarea>
    {/snippet}
  </FormField>
  {#if !oidcEnabled}
    <ReadOnlyNote role={undefined}>
      Save with OIDC enabled before linking your identity.
    </ReadOnlyNote>
  {/if}
  <button
    class="button button-secondary"
    type="button"
    onclick={onLinkIdentity}
    disabled={!oidcEnabled || busy}
  >
    {busyKey === 'oidc-link' ? 'Redirecting…' : 'Link my identity'}
  </button>
</section>
