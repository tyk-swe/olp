<script lang="ts">
  import Callout from '#lib/components/Callout.svelte';
  import CheckField from '#lib/components/CheckField.svelte';

  let {
    translation = $bindable(),
    codexCLIIdentity = $bindable(),
    hasCodex
  }: { translation: boolean; codexCLIIdentity: boolean; hasCodex: boolean } = $props();
</script>

<div class="form-field">
  <CheckField id="code-translation" label="Translate between client protocols" bind:checked={translation} />
  <small>Translates requests over HTTP when the subscription uses another protocol.</small>
</div>

{#if hasCodex || codexCLIIdentity}
  <div class="form-field">
    <CheckField
      id="code-codex-cli-identity"
      label="Enable Codex CLI identity compatibility"
      bind:checked={codexCLIIdentity}
    />
    <small>Normalizes Codex CLI headers and request structure.</small>
    {#if codexCLIIdentity}
      <Callout tone="warning">
        Using subscription accounts with Codex CLI identity compatibility may violate provider terms and risk account
        suspension. Review before publishing.
      </Callout>
    {/if}
  </div>
{/if}
