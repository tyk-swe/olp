<script lang="ts">
  import Dialog from '#lib/components/Dialog.svelte';
  import FormActions from '#lib/components/FormActions.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import TextareaField from '#lib/components/TextareaField.svelte';
  import ProjectScopeField from '#lib/domain/projects/ProjectScopeField.svelte';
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

  function resetDestinationForm() {
    draft = newDestinationDraft(draft.type, { name: '', url: '', projectId: draft.projectId });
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

<Dialog
  title="New destination"
  description="Where alerts are sent, such as a webhook or chat channel."
  placement="side"
  {onClose}
>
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
              placeholder="Full tokenized webhook URL, sealed"
              hint="Stored sealed and never shown again. It must use the same origin as the URL above."
              bind:value={draft.webhookUrl}
            />
          {:else if draft.type === 'pagerduty'}
            <InputField
              label="Routing key"
              autocomplete="off"
              required
              placeholder="PagerDuty Events API routing key, sealed"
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
              placeholder="Optional, sealed"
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
</Dialog>

<style>
  form :global(.form-actions.is-sticky) {
    margin-top: 1rem;
  }
</style>
