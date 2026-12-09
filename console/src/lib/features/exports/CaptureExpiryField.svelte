<script lang="ts">
  import SelectField from '#lib/components/SelectField.svelte';
  import { formatUTCDate } from '#lib/format.js';

  const {
    current,
    onChange
  }: { current: string | null | undefined; onChange: (expiry: string | null | undefined) => void } = $props();

  let choice = $state('');
  let preview = $state<string | null | undefined>();
  const expiry = $derived(preview === undefined ? current : preview);
  const options = [
    { value: '1', label: '1 hour from now' },
    { value: '4', label: '4 hours from now' },
    { value: '24', label: '24 hours from now' }
  ] as const;

  function select(event: Event & { currentTarget: HTMLSelectElement }) {
    const value = event.currentTarget.value;
    const next =
      value === ''
        ? undefined
        : value === 'never'
          ? null
          : new Date(Date.now() + Number(value) * 3_600_000).toISOString();
    preview = next;
    onChange(next);
  }
</script>

<SelectField
  label="Capture expiry"
  placeholder={current === undefined ? 'Never expires' : 'Keep current expiry'}
  {options}
  hint={expiry ? `Stops at ${formatUTCDate(expiry)}` : undefined}
  bind:value={choice}
  onchange={select}
>
  {#if current}<option value="never">Remove expiry</option>{/if}
</SelectField>
