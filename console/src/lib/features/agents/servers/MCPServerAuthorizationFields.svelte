<script lang="ts">
  import TextareaField from '#lib/components/TextareaField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import type { FieldErrors } from '#lib/editing/validation.js';
  import type { ServerDraft, ServerField } from './serverDraft.js';
  let { draft = $bindable(), errors }: { draft: ServerDraft; errors: FieldErrors<ServerField> } = $props();
</script>

<fieldset>
  <legend>Personal OAuth</legend>
  <CheckField label="Require individual grants" bind:checked={draft.oauth} />
  {#if draft.oauth}
    <InputField label="Client ID" error={errors.clientID} required bind:value={draft.clientID} />
    <InputField label="Audience" error={errors.audience} required bind:value={draft.audience} />
    <InputField label="Scopes separated by spaces" error={errors.scopes} required bind:value={draft.scopes} />
    <InputField
      label="Authorization endpoint"
      error={errors.authorizationEndpoint}
      type="url"
      bind:value={draft.authorizationEndpoint}
    />
    <InputField
      label="Token endpoint"
      error={errors.tokenEndpoint}
      type="url"
      required
      bind:value={draft.tokenEndpoint}
    />
    <InputField
      label="Device authorization endpoint"
      error={errors.deviceEndpoint}
      type="url"
      bind:value={draft.deviceEndpoint}
    />
    <InputField label="Entra delegated issuer" error={errors.entraIssuer} bind:value={draft.entraIssuer} />
    <InputField
      label="Entra client secret"
      error={errors.entraSecret}
      type="password"
      autocomplete="new-password"
      bind:value={draft.entraSecret}
    />
  {/if}
</fieldset>
<fieldset>
  <legend>Delegation</legend>
  <CheckField label="Enable delegation" bind:checked={draft.delegation} />
  {#if draft.delegation}
    <InputField
      label="Issuer"
      error={errors.delegationIssuer}
      type="url"
      required
      bind:value={draft.delegationIssuer}
    />
    <InputField label="Audience" error={errors.delegationAudience} required bind:value={draft.delegationAudience} />
    <TextareaField
      label="PKCS8 Ed25519 private key"
      error={errors.privateKey}
      full
      autocomplete="off"
      bind:value={draft.privateKey}
    />
  {/if}
</fieldset>
