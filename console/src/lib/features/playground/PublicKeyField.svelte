<script lang="ts">
  import InputField from '#lib/components/InputField.svelte';

  let {
    label = 'Inference API key',
    help,
    externalErrorId,
    value = $bindable('')
  }: { label?: string; help: string; externalErrorId?: string; value?: string } = $props();
</script>

<InputField {label} hint={help} {externalErrorId} type="password" autocomplete="off" spellcheck="false" bind:value />
