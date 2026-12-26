<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import { stateTitle } from '#lib/format.js';
  import { rateFieldPairs, type PriceFieldValues } from './priceEntry.js';

  let { canEdit, values = $bindable() }: { canEdit: boolean; values: PriceFieldValues } = $props();

  const rateFields = $derived(rateFieldPairs(values));

  const weekDays = [
    ['1', 'Mon'],
    ['2', 'Tue'],
    ['3', 'Wed'],
    ['4', 'Thu'],
    ['5', 'Fri'],
    ['6', 'Sat'],
    ['7', 'Sun']
  ] as const;

  function handoffRowRemoval(index: number, origin: Element | null, itemSelector: string, fallbackSelector: string) {
    const group = origin?.closest('.component-rows');
    void focusAfterRemoval({
      index,
      origin,
      container: () => group,
      getItems: () => group?.querySelectorAll<HTMLButtonElement>(itemSelector),
      fallback: fallbackSelector
    });
  }

  function removeContainerFee(index: number, origin?: Element | null) {
    values.containerFees = values.containerFees.filter((_, at) => at !== index);
    handoffRowRemoval(index, origin ?? null, '[data-remove-container-fee]', '[data-add-container-fee]');
  }

  function removeToolFee(index: number, origin?: Element | null) {
    values.toolFees = values.toolFees.filter((_, at) => at !== index);
    handoffRowRemoval(index, origin ?? null, '[data-remove-tool-fee]', '[data-add-tool-fee]');
  }

  function removeTier(index: number, origin?: Element | null) {
    values.tiers = values.tiers.filter((_, at) => at !== index);
    handoffRowRemoval(index, origin ?? null, '[data-remove-tier]', '[data-add-tier]');
  }

  function removeWindowPeriod(index: number, origin?: Element | null) {
    values.windowPeriods = values.windowPeriods.filter((_, at) => at !== index);
    handoffRowRemoval(index, origin ?? null, '[data-remove-window-period]', '[data-add-window-period]');
  }
</script>

<fieldset class="extra-components stack" disabled={!canEdit}>
  <legend>Additional components</legend>
  <div class="component-rows" role="group" aria-label="Container session fees">
    <p>Container session fees by memory tier</p>
    {#each values.containerFees as row, index (index)}
      <div class="component-row">
        <InputField label="Container memory tier" placeholder="1g" class="mono" bind:value={row.tier} />
        <InputField label="Fee per session" inputmode="decimal" placeholder="0.03" bind:value={row.fee} />
        <Button
          variant="quiet"
          small
          srContext={row.tier.trim() ? `container tier ${row.tier.trim()}` : `container tier ${index + 1}`}
          data-remove-container-fee
          onclick={(event) => removeContainerFee(index, event.currentTarget)}
        >
          Remove
        </Button>
      </div>
    {/each}
    <Button
      small
      class="self-start"
      data-add-container-fee
      onclick={() => {
        values.containerFees = [...values.containerFees, { tier: '', fee: '' }];
      }}
    >
      Add container tier
    </Button>
  </div>
  <div class="component-rows" role="group" aria-label="Tool fees">
    {#each values.toolFees as row, index (index)}
      <div class="component-row">
        <InputField label="Tool name" placeholder="web_search" class="mono" bind:value={row.name} />
        <InputField label="Fee" inputmode="decimal" placeholder="0.010" bind:value={row.fee} />
        <Button
          variant="quiet"
          small
          srContext={row.name.trim() ? `tool fee ${row.name.trim()}` : `tool fee ${index + 1}`}
          data-remove-tool-fee
          onclick={(event) => removeToolFee(index, event.currentTarget)}
        >
          Remove
        </Button>
      </div>
    {/each}
    <Button
      small
      class="self-start"
      data-add-tool-fee
      onclick={() => {
        values.toolFees = [...values.toolFees, { name: '', fee: '' }];
      }}
    >
      Add tool fee
    </Button>
  </div>
  <div class="component-rows" role="group" aria-label="Input-token tiers">
    {#each values.tiers as row, index (index)}
      <div class="component-row">
        <InputField label="Above input tokens" inputmode="numeric" placeholder="1000000" bind:value={row.threshold} />
        {#each rateFields.filter(([, value]) => value.trim() !== '') as [field, parentValue] (field)}
          <InputField
            label={stateTitle(field)}
            inputmode="decimal"
            placeholder={parentValue}
            bind:value={row.rates[field]}
          />
        {/each}
        <Button
          variant="quiet"
          small
          srContext={row.threshold.trim()
            ? `input-token tier ${row.threshold.trim()}`
            : `input-token tier ${index + 1}`}
          data-remove-tier
          onclick={(event) => removeTier(index, event.currentTarget)}
        >
          Remove
        </Button>
      </div>
    {/each}
    <Button
      small
      class="self-start"
      data-add-tier
      onclick={() => {
        const rates = Object.fromEntries(
          rateFields.filter(([, value]) => value.trim() !== '').map(([field]) => [field, ''])
        );
        values.tiers = [...values.tiers, { threshold: '', rates }];
      }}
    >
      Add tier
    </Button>
  </div>
  <div class="component-rows" role="group" aria-label="Time windows">
    <div class="component-row">
      <InputField label="Window time zone" class="mono" placeholder="America/New_York" bind:value={values.windowZone} />
    </div>
    {#each values.windowPeriods as period, index (index)}
      <div class="component-row">
        <div class="weekday-toggles" role="group" aria-label={`Window ${index + 1} days`}>
          {#each weekDays as [day, label] (day)}
            {@const active = period.days.includes(Number(day))}
            <Button
              small
              variant={active ? 'primary' : 'secondary'}
              aria-pressed={active}
              onclick={() => {
                const value = Number(day);
                period.days = active ? period.days.filter((d) => d !== value) : [...period.days, value];
              }}
            >
              {label}
            </Button>
          {/each}
        </div>
        <InputField label="Start" placeholder="00:00" inputmode="numeric" bind:value={period.start} />
        <InputField label="End" placeholder="24:00" inputmode="numeric" bind:value={period.end} />
        <InputField label="Multiplier" inputmode="decimal" placeholder="0.75" bind:value={period.multiplier} />
        <Button
          variant="quiet"
          small
          srContext={`window period ${index + 1}`}
          data-remove-window-period
          onclick={(event) => removeWindowPeriod(index, event.currentTarget)}
        >
          Remove
        </Button>
      </div>
    {/each}
    <Button
      small
      class="self-start"
      data-add-window-period
      onclick={() => {
        values.windowPeriods = [...values.windowPeriods, { days: [], start: '', end: '', multiplier: '' }];
      }}
    >
      Add window period
    </Button>
  </div>
</fieldset>

<style>
  .extra-components {
    grid-column: 1 / -1;
  }
  legend {
    margin-bottom: var(--space-tight);
    padding: 0;
    font-weight: 600;
  }
  .component-rows {
    display: grid;
    gap: 0.75rem;
  }
  .component-row {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 9rem), 1fr));
    align-items: end;
    gap: 0.75rem;
  }
  .weekday-toggles {
    display: flex;
    grid-column: 1 / -1;
    flex-wrap: wrap;
    gap: var(--space-tight);
  }
  .component-row > :global(.button) {
    justify-self: start;
  }
</style>
