<script lang="ts">
  import { untrack } from 'svelte';

  let { message = '', revision }: { message?: string; revision?: number | string } = $props();

  let announced = $state('');
  let mounted = false;

  $effect(() => {
    const next = message.trim();
    const rev = revision;
    void rev;

    if (!mounted) {
      mounted = true;
      if (!next) {
        announced = '';
        return;
      }
      announced = '';
      const timer = setTimeout(() => {
        announced = next;
      }, 0);
      return () => clearTimeout(timer);
    }

    if (!next) {
      announced = '';
      return;
    }

    const current = untrack(() => announced);
    if (current === next) {
      announced = '';
      const timer = setTimeout(() => {
        announced = next;
      }, 0);
      return () => clearTimeout(timer);
    }

    announced = next;
  });
</script>

<p class="sr-only" role="status" aria-atomic="true">{announced}</p>
