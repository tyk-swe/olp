<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import Callout from '#lib/components/Callout.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import StatusBadge, { type StatusTone } from '#lib/components/StatusBadge.svelte';
  import { useMutation, type ActionFeedback } from '#lib/editing/action.svelte.js';
  import { focusFormError } from '#lib/editing/focusError.js';
  import { notify } from '#lib/components/toasts.svelte.js';
  import { validated, type Validation } from '#lib/editing/validation.js';
  import { updateRule, type Rule } from './api';

  type Silence = NonNullable<Rule['silence']>;
  type SilenceField = 'startsAt' | 'endsAt';

  const silenceServerFields: Readonly<Record<string, SilenceField>> = { silence: 'endsAt' };

  function endError(start: Date, end: Date) {
    if (Number.isNaN(end.valueOf())) return 'Enter an end time.';
    if (end <= start) return 'Enter an end time after the start time.';
    return undefined;
  }

  function validateSilence(startsAt: string, endsAt: string): Validation<Silence, SilenceField> {
    const start = new Date(`${startsAt}Z`);
    const end = new Date(`${endsAt}Z`);
    return validated(
      { startsAt: Number.isNaN(start.valueOf()) ? 'Enter a start time.' : undefined, endsAt: endError(start, end) },
      () => ({ starts_at: start.toISOString(), ends_at: end.toISOString() })
    );
  }

  let { rule, disabled, saved }: { rule: Rule; disabled: boolean; saved: (rule: Rule) => Promise<void> } = $props();

  const action = useMutation<SilenceField>();
  let startsAt = $state('');
  let endsAt = $state('');
  let now = $state(Date.now());
  const silence = $derived(rule.silence);
  const status = $derived(
    !silence
      ? 'No silence'
      : now < Date.parse(silence.starts_at)
        ? 'Scheduled'
        : now < Date.parse(silence.ends_at)
          ? 'Active'
          : 'Expired'
  );
  const statusTone = $derived<StatusTone>(
    status === 'Active' ? 'warning' : status === 'Scheduled' ? 'accent' : 'neutral'
  );

  const nextBoundaryMs = $derived.by(() => {
    if (!silence) return null;
    const start = Date.parse(silence.starts_at);
    if (now < start) return start - now;
    const end = Date.parse(silence.ends_at);
    if (now < end) return end - now;
    return null;
  });

  $effect(() => {
    const remaining = nextBoundaryMs;
    if (remaining === null) return;
    const delay = Math.min(Math.max(remaining, 0), 2_147_483_647);
    const timer = setTimeout(() => {
      now = Date.now();
    }, delay);
    return () => clearTimeout(timer);
  });

  const utcLabel = (date: string) => date.replace('T', ' ').replace(/(?:\.0+)?Z$/, ' UTC');

  function setSilence(window: Rule['silence'], feedback?: ActionFeedback<SilenceField>) {
    return action.submit(
      { current: rule, patch: { silence: window } },
      ({ current, patch }, key) => updateRule(current, patch, key),
      async (value) => {
        now = Date.now();
        startsAt = endsAt = '';
        notify(window ? 'Silence saved.' : 'Silence canceled.');
        await saved(value);
      },
      feedback
    );
  }

  async function schedule(event: SubmitEvent & { currentTarget: HTMLFormElement }) {
    event.preventDefault();
    const form = event.currentTarget;
    const checked = validateSilence(startsAt, endsAt);
    if (!action.check(checked)) return focusFormError(form);
    const accepted = await setSilence(checked.value, { serverFields: silenceServerFields });
    if (!accepted) await focusFormError(form);
  }
</script>

<section class="silence-editor" aria-labelledby="rule-silence-title">
  <h3 id="rule-silence-title">Notification silence</h3>
  <p class="section-help">Pauses new triggers for this rule; queued deliveries still send.</p>
  <p class="silence-status" aria-live="polite">
    <StatusBadge label={status} tone={statusTone} />
    {#if silence}
      <span>
        Starts <time datetime={silence.starts_at}>
          {utcLabel(silence.starts_at)}
        </time>
      </span>
      <span>
        Ends <time datetime={silence.ends_at}>{utcLabel(silence.ends_at)}</time>
      </span>
    {/if}
  </p>
  {#if action.error}<Callout tone="danger">{action.error}</Callout>{/if}
  {#if status === 'Scheduled' || status === 'Active'}
    <Button small disabled={disabled || action.busy} aria-busy={action.busy} onclick={() => setSilence(null)}>
      Cancel silence
    </Button>
  {:else}
    <form class="silence-fields" novalidate onsubmit={schedule}>
      <InputField
        label="Start (UTC)"
        error={action.fieldErrors.startsAt}
        type="datetime-local"
        required
        bind:value={startsAt}
        disabled={disabled || action.busy}
      />
      <InputField
        label="End (UTC)"
        error={action.fieldErrors.endsAt}
        type="datetime-local"
        required
        bind:value={endsAt}
        disabled={disabled || action.busy}
      />
      <div class="page-actions">
        <Button small type="submit" disabled={disabled || action.busy} aria-busy={action.busy}>Schedule silence</Button>
      </div>
    </form>
  {/if}
</section>

<style>
  .silence-editor {
    display: grid;
    justify-items: start;
    gap: 0.75rem;
    padding: 0.75rem;
  }

  h3 {
    font-weight: 500;
  }

  .silence-status,
  .silence-fields {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.75rem;
  }

  .silence-fields {
    align-items: start;
  }

  .silence-fields .page-actions {
    flex-basis: 100%;
  }
</style>
