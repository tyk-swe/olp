<script lang="ts">
  export type StatusTone = 'neutral' | 'accent' | 'success' | 'warning' | 'danger';

  let { label, tone = 'neutral' }: { label: string; tone?: StatusTone } = $props();
</script>

<span class={['badge', tone !== 'neutral' && tone]}>{label}</span>
