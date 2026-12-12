<script lang="ts" generics="Values extends ProviderEditValues">
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import type { ProviderEditValues } from '#lib/features/providers/providerEditor.js';
  import type { components } from '#lib/management/schema.js';

  let {
    values = $bindable(),
    disabled = false,
    onChange
  }: { values: Values; disabled?: boolean; onChange?: () => void } = $props();

  const periodLabels: Record<components['schemas']['Commitment']['period'], string> = {
    hour: 'Hour',
    day: 'Day',
    month: 'Month'
  };
  const fieldsDisabled = $derived(disabled || !values.document.fieldsAvailable);
  const amount = $derived(values.document.text(['options', 'commitment', 'amount']));
  const period = $derived(values.document.text(['options', 'commitment', 'period']));

  function update(nextAmount: string, nextPeriod: string) {
    if (!nextAmount.trim()) {
      values.document.set(['options', 'commitment'], undefined);
    } else {
      values.document.set(['options', 'commitment'], { amount: nextAmount.trim(), period: nextPeriod || 'day' });
    }
    onChange?.();
  }
</script>

<InputField
  label="Commitment amount"
  value={amount}
  inputmode="decimal"
  placeholder="300.00"
  disabled={fieldsDisabled}
  oninput={(event) => update(event.currentTarget.value, period)}
  hint="For provisioned capacity, priced attempts cost zero, this amount is spread across the period's priced usage, and first activation charges the full current period. Disabling traffic keeps the commitment, while published changes and removal (leave empty) apply after the current UTC period, with period changes waiting for a boundary both periods share."
/>
<SelectField
  label="Commitment period"
  value={period || 'day'}
  disabled={fieldsDisabled || !amount.trim()}
  onchange={(event) => update(amount, event.currentTarget.value)}
  options={periodLabels}
/>
