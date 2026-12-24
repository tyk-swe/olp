<script lang="ts">
  import { untrack } from 'svelte';
  import Button from '#lib/components/Button.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import FieldError from '#lib/components/FieldError.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import { useMutation } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { serverFields, validatePermissions, type NetworkField } from './permissions.js';
  import type { Permissions, StageJob } from './api.js';
  import type { Build } from '#lib/domain/plugins/api.js';

  let {
    initial,
    suggestions = [],
    submit,
    send,
    onSaved,
    refresh,
    onCancel,
    busy = $bindable(false),
    disabled = false
  }: {
    initial?: Permissions;
    suggestions?: StageJob['suggested_origins'];
    submit: string;
    send: (body: Permissions, requestId: string) => Promise<Build>;
    onSaved: (build: Build) => void;
    refresh: () => Promise<unknown>;
    onCancel: () => void;
    busy: boolean;
    disabled?: boolean;
  } = $props();
  const id = $props.id();
  const modeErrorId = `${id}-mode-error`;
  const action = useMutation<NetworkField>(() => refresh());
  const draft = $state(
    untrack(() => ({
      mode: initial?.egress_mode ?? 'allowlist',
      selected: suggestions.filter((item) => item.confidence === 'high').map((item) => item.origin),
      custom: initial?.allowed_origins.slice() ?? []
    }))
  );
  $effect(() => {
    busy = action.busy;
  });
  async function save(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    const checked = validatePermissions(draft.mode, [...draft.selected, ...draft.custom]);
    if (!action.check(checked)) return focusFormError(form);
    if (!(await action.submit(checked.value, send, onSaved, { serverFields }))) await focusFormError(form);
  }
</script>

<form class="stack" novalidate onsubmit={save}>
  <fieldset class="stack" disabled={action.busy} aria-describedby={action.fieldErrors.mode ? modeErrorId : undefined}>
    <legend>Network access</legend>
    <label class="check-field">
      <input
        type="radio"
        name="mode"
        bind:group={draft.mode}
        value="allowlist"
        aria-describedby={action.fieldErrors.mode ? modeErrorId : undefined}
      />Strict origin allowlist
    </label>
    <label class="check-field">
      <input
        type="radio"
        name="mode"
        bind:group={draft.mode}
        value="public_https"
        aria-describedby={action.fieldErrors.mode ? modeErrorId : undefined}
      />Allow public HTTPS
    </label>
    <FieldError id={modeErrorId} message={action.fieldErrors.mode} />
    {#if draft.mode === 'public_https'}
      <Callout tone="warning">
        This plugin can send data to any public HTTPS site. OLP still blocks private, loopback and metadata IP
        addresses.
      </Callout>
    {:else}
      <p class="section-help">
        Only selected and custom origins are allowed. Leave the list empty to block all network access.
      </p>
      {#each suggestions as item (item.origin)}
        <label class="check-field">
          <input type="checkbox" value={item.origin} bind:group={draft.selected} /><span>
            <code>{item.origin}</code><br /><small>{item.confidence} confidence · {item.reason}</small>
          </span>
        </label>
      {/each}
      {#each draft.custom as origin, i (i)}
        <div class="origin">
          <InputField
            label={`Custom origin ${i + 1}`}
            placeholder="https://api.example.com"
            bind:value={draft.custom[i]}
            spellcheck={false}
          />
          <Button
            aria-label={`Remove ${origin || 'origin ' + (i + 1)}`}
            onclick={() => {
              draft.custom = draft.custom.filter((_, index) => index !== i);
            }}
          >
            Remove
          </Button>
        </div>
      {/each}
      <Button
        class="self-start"
        onclick={() => {
          draft.custom = [...draft.custom, ''];
        }}
      >
        Add origin
      </Button>
    {/if}
  </fieldset>
  <FormErrorSummary
    message={action.fieldErrors.origins ||
      (action.conflict
        ? 'Permissions changed. Close this drawer and reopen it to review the current settings.'
        : action.error)}
  />
  <FormActions
    {submit}
    busy={action.busy}
    busyLabel="Saving…"
    disabled={disabled || action.conflict}
    {onCancel}
    sticky
  />
</form>

<style>
  .origin {
    display: grid;
    grid-template-columns: minmax(0, 1fr) auto;
    align-items: end;
    gap: var(--space);
  }
  code {
    overflow-wrap: anywhere;
  }
</style>
