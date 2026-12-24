<script lang="ts">
  import CheckField from '#lib/components/CheckField.svelte';

  let {
    translation = $bindable(),
    codexCLIIdentity = $bindable(),
    hasCodex,
    translationErrorId
  }: { translation: boolean; codexCLIIdentity: boolean; hasCodex: boolean; translationErrorId?: string } = $props();
</script>

<div class="form-field">
  <CheckField
    id="code-translation"
    label="Translate between client protocols"
    bind:checked={translation}
    aria-invalid={translationErrorId ? 'true' : undefined}
    aria-describedby={translationErrorId}
  />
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
  </div>
{/if}
