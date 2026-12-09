<script lang="ts">
  import InputField from '#lib/components/InputField.svelte';

  let {
    label = 'Inference API key',
    help,
    value = $bindable('')
  }: { label?: string; help: string; value?: string } = $props();
</script>

<InputField {label} hint={help} type="password" autocomplete="off" spellcheck="false" bind:value />
