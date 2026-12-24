<script lang="ts">
  import CheckField from '#lib/components/CheckField.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import type { CodeAccount, CodeResearchService } from '#lib/features/code-mode/api.js';

  let {
    research = $bindable(),
    researchAccount = $bindable(),
    researchServices = $bindable(),
    researchAccounts,
    services,
    error
  }: {
    research: boolean;
    researchAccount: string;
    researchServices: CodeResearchService[];
    researchAccounts: CodeAccount[];
    services: readonly { id: string; label: string }[];
    error?: string;
  } = $props();
  const id = $props.id();
  const errorId = `${id}-research-error`;
</script>

<CheckField
  id="code-research-enabled"
  label="Enable Z.ai research MCP tools"
  bind:checked={research}
  aria-invalid={error ? 'true' : undefined}
  aria-describedby={error ? errorId : undefined}
/>
<FieldError id={errorId} message={error} />
{#if research}
  <div class="form-field">
    <label for="code-research-account">Research account</label>
    <SelectField
      inline
      id="code-research-account"
      label="Research account"
      placeholder="Choose a Z.ai account"
      bind:value={researchAccount}
      aria-invalid={error ? 'true' : undefined}
      aria-describedby={error ? errorId : undefined}
      options={researchAccounts.map((account) => ({ value: account.id, label: account.name }))}
    >
      {#if researchAccount && !researchAccounts.some((account) => account.id === researchAccount)}
        <option value={researchAccount}>Current account · unavailable</option>
      {/if}
    </SelectField>
    <small> Uses an enrolled Z.ai global account in this pool independently of the route’s coding models. </small>
    {#if !researchAccounts.length}
      <small> Add an eligible Z.ai global account to this pool to enable research. </small>
    {/if}
  </div>
  <fieldset>
    <legend>Research services</legend>
    {#each services as service (service.id)}
      <label class="check-field">
        <input type="checkbox" value={service.id} bind:group={researchServices} />
        {service.label}
      </label>
    {/each}
  </fieldset>
{/if}
