<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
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
  <p class="section-help">One <code>claim-value=role</code> per line. Email mappings take precedence.</p>
  <TextareaField
    label="Email mappings"
    error={errors.emailMappings}
    class="mono"
    bind:value={emailMappings}
    disabled={!canManage}
    placeholder="owner@example.com=owner"
  />
  <TextareaField
    label="Group mappings"
    error={errors.groupMappings}
    class="mono"
    bind:value={groupMappings}
    disabled={!canManage}
    placeholder="platform-team=operator"
  />
  {#if !oidcEnabled}
    <p class="section-help">Save with OIDC enabled before linking your identity.</p>
  {/if}
  <Button onclick={onLinkIdentity} busy={busyKey === 'oidc-link'} disabled={!oidcEnabled || busy}>
    {busyKey === 'oidc-link' ? 'Redirecting…' : 'Link my identity'}
  </Button>
</section>
