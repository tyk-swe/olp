<script lang="ts">
  import TextareaField from '#lib/components/TextareaField.svelte';
  let {
    value = $bindable(''),
    disabled = false,
    error
  }: { value?: string; disabled?: boolean; error?: string } = $props();
</script>

<TextareaField
  label="Pinned external credential reference"
  aria-label="Pinned external credential reference"
  class="mono"
  {error}
  bind:value
  {disabled}
  rows={5}
  spellcheck="false"
  placeholder={'{"store":"gcp","secret_id":"projects/project/secrets/provider","version":"1"}'}
  hint="Immutable secret version ARN/URI (AWS, GCP, Azure, or Vault KV v2)."
/>
