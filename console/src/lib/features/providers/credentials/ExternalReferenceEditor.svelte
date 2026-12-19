<script lang="ts">
  import TextareaField from '#lib/components/TextareaField.svelte';
  let {
    value = $bindable(''),
    disabled = false,
    error
  }: { value?: string; disabled?: boolean; error?: string } = $props();
</script>

<TextareaField
  label="External credential reference"
  aria-label="External credential reference"
  class="mono"
  {error}
  bind:value
  {disabled}
  rows={5}
  spellcheck="false"
  placeholder={'{"store":"gcp","secret_id":"projects/project/secrets/provider","version":"1"}'}
  hint="Use a version ID to pin the secret. With latest or AWSCURRENT, the value can change on refresh."
/>
