<script lang="ts">
  import type { Snippet } from 'svelte';

  let { children, role = 'note' }: { children: Snippet; role?: string | undefined } = $props();
</script>

<p class="read-only-note" {role}>{@render children()}</p>
