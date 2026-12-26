<script lang="ts">
  let { class: className = '' }: { class?: string } = $props();
</script>

<p class={['form-required-legend', className].filter(Boolean).join(' ')}>
  Fields marked with <span class="required-marker">*</span> are required.
</p>
