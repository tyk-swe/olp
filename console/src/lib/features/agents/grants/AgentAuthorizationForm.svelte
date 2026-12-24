<script lang="ts">
  import Button from '#lib/components/Button.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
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
  <label class="form-field">
    Agent API key UUID <input
      value={pageState.agentKeyID}
      disabled={working}
      oninput={(event) => patch({ agentKeyID: event.currentTarget.value })}
      required
    />
  </label>
  <div class="page-actions">
    <Button type="submit" disabled={working || !pageState.agentID} {busy}>Start agent key enrollment</Button>
  </div>
</form>
