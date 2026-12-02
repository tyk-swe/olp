<script lang="ts">
  import CodeModeLayout from '#lib/features/code-mode/CodeModeLayout.svelte';

  let { children } = $props();
</script>

<CodeModeLayout>{@render children()}</CodeModeLayout>
