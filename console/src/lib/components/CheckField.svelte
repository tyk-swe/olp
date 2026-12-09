<script lang="ts">
  import type { Snippet } from 'svelte';
  import type { HTMLInputAttributes } from 'svelte/elements';

  type Props = Omit<HTMLInputAttributes, 'type' | 'checked' | 'bind:checked' | 'children'> & {
    label?: string;
    checked?: boolean;
    children?: Snippet;
  };

  let { label, checked = $bindable(false), children, ...input }: Props = $props();
</script>

<label class="check-field"><input type="checkbox" {...input} bind:checked />{label}{@render children?.()}</label>
