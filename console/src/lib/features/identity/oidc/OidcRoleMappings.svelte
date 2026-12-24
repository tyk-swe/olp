<script lang="ts">
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import JsonField from '#lib/components/JsonField.svelte';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import RoleMappingListField from '../RoleMappingListField.svelte';
  import { ROLE_MAPPING_EMAIL_TEMPLATE, ROLE_MAPPING_GROUP_TEMPLATE, readRoleMappingRows } from '../roleMappings';
  import type { OidcField } from './oidcDraft';

  let {
    emailMappings = $bindable('[]'),
    groupMappings = $bindable('[]'),
    canManage,
    oidcEnabled,
    busy,
    busyKey,
    errors,
    onLinkIdentity,
    onChange
  }: {
    emailMappings: string;
    groupMappings: string;
    canManage: boolean;
    oidcEnabled: boolean;
    busy: boolean;
    busyKey: string;
    errors: FieldErrors<OidcField>;
    onLinkIdentity: () => void;
    onChange?: () => void;
  } = $props();

  const mappingsJsonInvalid = $derived(
    readRoleMappingRows(emailMappings) === null || readRoleMappingRows(groupMappings) === null
  );
</script>

<section class="card stack-card" aria-labelledby="mapping-heading">
  <h2 id="mapping-heading">Roles from your identity provider</h2>
  <p class="section-help">Email mappings take precedence over group mappings.</p>
  <RoleMappingListField
    label="Email mappings"
    claimLabel="Email claim value"
    placeholder="owner@example.com"
    disabled={!canManage}
    bind:value={emailMappings}
    onChange={() => onChange?.()}
  />
  <hr class="mapping-divider" />
  <RoleMappingListField
    label="Group mappings"
    claimLabel="Group claim value"
    placeholder="platform-team"
    disabled={!canManage}
    bind:value={groupMappings}
    onChange={() => onChange?.()}
  />
  <Advanced
    defer={false}
    label="Edit as JSON"
    open={mappingsJsonInvalid || Boolean(errors.emailMappings || errors.groupMappings)}
  >
    <JsonField
      label="Email role mappings (JSON)"
      rootType="array"
      error={errors.emailMappings}
      template={ROLE_MAPPING_EMAIL_TEMPLATE}
      rows={4}
      disabled={!canManage}
      bind:value={emailMappings}
      onValueChange={() => onChange?.()}
    />
    <JsonField
      label="Group role mappings (JSON)"
      rootType="array"
      hint="Use an array of objects with claim_value and role."
      error={errors.groupMappings}
      template={ROLE_MAPPING_GROUP_TEMPLATE}
      rows={4}
      disabled={!canManage}
      bind:value={groupMappings}
      onValueChange={() => onChange?.()}
    />
  </Advanced>
  {#if !oidcEnabled}
    <p class="section-help">Save with OIDC enabled before linking your identity.</p>
  {/if}
  <Button onclick={onLinkIdentity} busy={busyKey === 'oidc-link'} disabled={!oidcEnabled || busy}>
    {busyKey === 'oidc-link' ? 'Redirecting…' : 'Link my identity'}
  </Button>
</section>

<style>
  .mapping-divider {
    margin: 0;
    border: 0;
    border-top: 1px solid var(--border-hairline);
  }
</style>
