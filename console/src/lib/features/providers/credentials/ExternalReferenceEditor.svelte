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
  hint="Use AWS Secrets Manager, GCP Secret Manager, Azure Key Vault or Vault KV v2 with an immutable version. The server reads it with its workload identity and validates it before activation."
/>
