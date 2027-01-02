<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import { apiKeyOptions } from '#lib/domain/options.js';
  import type { PublicationSummary } from '#lib/domain/publications/api.js';
  import type { PageState } from './grantsState.js';
  import type { PersonalGrantEnrollment } from './grantEnrollment.svelte.js';
  import type { CreateQueryResult } from '@tanstack/svelte-query';

  let {
    pageState,
    agents,
    working,
    busy = false,
    patch,
    enrollment,
    startAgentEnrollment
  }: {
    pageState: PageState;
    agents: CreateQueryResult<PublicationSummary[]>;
    working: boolean;
    busy?: boolean;
    patch: (values: Partial<PageState>) => void;
    enrollment: PersonalGrantEnrollment;
    startAgentEnrollment: () => Promise<void>;
  } = $props();
</script>

<form
  class="card form-card"
  onsubmit={(event) => {
    event.preventDefault();
    void startAgentEnrollment();
  }}
>
  <SelectField
    label="Published agent"
    placeholder="Select an agent"
    value={pageState.agentID}
    disabled={working}
    required
    options={(agents.data ?? [])
      .filter((item) => item.revision_id && !item.retired)
      .map((item) => ({ value: item.id, label: item.name }))}
    onchange={(event) => {
      enrollment.clearInvitation();
      patch({ agentID: event.currentTarget.value });
    }}
  />
  <FormField label="Agent API key" required>
    {#snippet control(attributes)}
      <EntityPicker
        {...attributes}
        source={apiKeyOptions}
        emptyLabel="Choose an API key"
        disabled={working}
        value={pageState.agentKeyID}
        onchange={(next) => patch({ agentKeyID: next })}
      />
    {/snippet}
  </FormField>
  <div class="page-actions">
    <Button type="submit" disabled={working || !pageState.agentID || !pageState.agentKeyID.trim()} {busy}>
      Start agent key enrollment
    </Button>
  </div>
</form>
