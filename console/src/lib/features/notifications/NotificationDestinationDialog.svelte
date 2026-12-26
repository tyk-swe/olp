<script lang="ts">
  import { untrack } from 'svelte';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import { SECRETS } from '#lib/copy/glossary.js';
  import ProjectScopeField from '#lib/domain/projects/ProjectScopeField.svelte';
  import { hasChanges } from '#lib/editing/unsavedChanges.js';
  import { destinationTypes, isChat } from './presentation';
  import { newDestinationDraft, type DestinationDraft } from './destinationDraft';

  let {
    busy,
    error,
    canManage,
    installationWide,
    onClose,
    onSubmit
  }: {
    busy: boolean;
    error: string;
    canManage: boolean;
    installationWide: boolean;
    onClose: () => void;
    onSubmit: (draft: DestinationDraft) => Promise<boolean>;
  } = $props();

  let draft = $state<DestinationDraft>(newDestinationDraft('webhook'));
  let baseline = $state.raw<DestinationDraft>(untrack(() => $state.snapshot(draft)));
  const dirty = $derived(hasChanges(baseline, $state.snapshot(draft)));

  function resetDestinationForm() {
    draft = newDestinationDraft(draft.type, { name: '', url: '', projectId: draft.projectId });
    baseline = $state.snapshot(draft);
  }

  async function submit(event: SubmitEvent) {
    event.preventDefault();
    if (!canManage || busy || !draft.name.trim() || !draft.url.trim()) return;
    const trimmed: DestinationDraft = { ...draft, name: draft.name.trim(), url: draft.url.trim() };
    if (!(await onSubmit(trimmed))) return;
    resetDestinationForm();
    onClose();
  }
</script>

<FormDialog title="New destination" placement="side" requiredLegend {dirty} {busy} {onClose}>
  {#snippet children(close)}
    <form novalidate onsubmit={submit}>
      <fieldset disabled={busy}>
        <div class="form-grid">
          <InputField label="Name" required bind:value={draft.name} />
          <SelectField
            label="Type"
            value={draft.type}
            options={destinationTypes}
            onchange={(event) => {
              const selected = destinationTypes.find((option) => option.value === event.currentTarget.value);
              if (selected)
                draft = newDestinationDraft(selected.value, {
                  name: draft.name,
                  url: draft.url,
                  projectId: draft.projectId
                });
            }}
          />
          <InputField
            label={isChat(draft.type)
              ? 'Channel origin URL'
              : draft.type === 'pagerduty'
                ? 'Events API endpoint'
                : draft.type === 'email'
                  ? 'SMTP URL'
                  : 'Webhook URL'}
            type="url"
            required
            placeholder={isChat(draft.type)
              ? 'https://hooks.slack.com'
              : draft.type === 'pagerduty'
                ? 'https://events.pagerduty.com/v2/enqueue'
                : draft.type === 'email'
                  ? 'smtps://smtp.example.com:465'
                  : 'https://hooks.example.com/olp'}
            bind:value={draft.url}
          />
          <ProjectScopeField id="dest-project" bind:value={draft.projectId} unassigned={installationWide} />
          {#if draft.type === 'slack' || draft.type === 'msteams' || draft.type === 'discord'}
            <InputField
              label="Channel webhook URL"
              autocomplete="off"
              required
              placeholder={SECRETS.channelWebhookPlaceholder}
              hint={SECRETS.channelWebhookHint}
              bind:value={draft.webhookUrl}
            />
          {:else if draft.type === 'pagerduty'}
            <InputField
              label="Routing key"
              autocomplete="off"
              required
              placeholder={SECRETS.routingKeyPlaceholder}
              hint={SECRETS.writeOnlyHint}
              bind:value={draft.routingKey}
            />
          {:else if draft.type === 'email'}
            <InputField label="From address" required placeholder="alerts@example.com" bind:value={draft.from} />
            <TextareaField
              label="To addresses (one per line)"
              required
              rows={2}
              placeholder="ops@example.com"
              bind:value={draft.to}
            />
            <InputField label="Subject prefix" placeholder="Optional [OLP] prefix" bind:value={draft.subjectPrefix} />
            <TextareaField
              label="CA certificate (PEM)"
              rows={3}
              placeholder="Optional pinned CA bundle"
              bind:value={draft.caCertificate}
            />
            <InputField label="SMTP username" autocomplete="off" placeholder="Optional" bind:value={draft.username} />
            <InputField
              label="SMTP password"
              type="password"
              autocomplete="new-password"
              placeholder={SECRETS.smtpPasswordPlaceholder}
              hint={SECRETS.writeOnlyHint}
              bind:value={draft.password}
            />
          {:else if draft.type === 'webhook'}
            <InputField
              label="Signing secret"
              autocomplete="off"
              placeholder="Optional HMAC secret"
              bind:value={draft.secret}
            />
          {/if}
        </div>
      </fieldset>
      <FormErrorSummary message={error} />
      <FormActions
        sticky
        submit="Create destination"
        busyLabel="Creating…"
        {busy}
        disabled={!draft.name.trim() || !draft.url.trim()}
        onCancel={close}
      />
    </form>
  {/snippet}
</FormDialog>
