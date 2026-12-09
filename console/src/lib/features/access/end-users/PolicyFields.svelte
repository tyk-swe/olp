<script lang="ts">
  import CheckField from '#lib/components/CheckField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import Button from '#lib/components/Button.svelte';
  import Advanced from '#lib/components/Advanced.svelte';
  import LimitFields from '#lib/features/budgets/LimitFields.svelte';
  import { limitForm } from '#lib/features/budgets/limitForm.js';
  import { type PolicyForm } from './policy';
  let {
    form = $bindable(),
    prefix,
    disabled = false
  }: { form: PolicyForm; prefix: string; disabled?: boolean } = $props();
</script>

<fieldset class="policy" {disabled}>
  <legend>Per-end-user limits</legend>
  <CheckField bind:checked={form.enabled} label="Enable end-user policy" />
  {#if form.enabled}<InputField
      label="End-user limit template"
      bind:value={form.limitTemplate}
      {disabled}
      maxlength={100}
      hint="The template caps defaults and digest overrides independently. Empty detaches the template."
    />
    <p class="section-help">
      Each identified user gets these limits. Blank limits are unlimited. Policies on other boundaries still apply.
    </p>
    <LimitFields allowInheritedBasis bind:form={form.defaults} {prefix} />
    <Advanced label="Digest overrides and blocking">
      <p class="section-help">
        An override replaces all defaults here for one digest. A blocked digest is refused regardless of its limits.
      </p>
      {#each form.overrides as override, index (override.id)}
        <fieldset class="override">
          <legend>Override {index + 1}</legend>
          <InputField
            label="End-user digest"
            bind:value={override.digest}
            maxlength={64}
            spellcheck="false"
            autocomplete="off"
          />
          <LimitFields allowInheritedBasis bind:form={override.limits} prefix={`${prefix}-${override.id}`} />
          <Button
            variant="quiet"
            small
            onclick={() => (form.overrides = form.overrides.filter((row) => row.id !== override.id))}
          >
            Remove override {index + 1}
          </Button>
        </fieldset>
      {/each}
      <Button
        small
        class="add-override"
        disabled={form.overrides.length >= 256}
        onclick={() => form.overrides.push({ id: crypto.randomUUID(), digest: '', limits: limitForm(undefined, '') })}
      >
        Add digest override
      </Button>
      <div class="form-field blocked">
        <label for={`${prefix}-blocked`}>Blocked digests</label>
        <textarea
          id={`${prefix}-blocked`}
          bind:value={form.blocked}
          rows={3}
          spellcheck="false"
          aria-describedby={`${prefix}-blocked-help`}></textarea>
        <small id={`${prefix}-blocked-help`}>
          One lowercase SHA-256 digest per line, up to 256. Use the key’s end-user lookup to derive a digest.
        </small>
      </div>
    </Advanced>
  {/if}
</fieldset>

<style>
  .policy {
    margin: 1rem 0;
  }

  legend {
    margin-bottom: 0.75rem;
    font-weight: 600;
  }

  .override {
    padding: var(--space) 0 0;
    border-top: 1px solid var(--border-hairline);
  }

  .override > :global(button) {
    margin-top: var(--space);
  }

  .policy :global(.add-override) {
    justify-self: start;
  }
</style>
