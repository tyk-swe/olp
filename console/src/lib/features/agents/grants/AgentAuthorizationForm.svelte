<script lang="ts">
  import Button from '#lib/components/Button.svelte';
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
  <label class="form-field">
    Published agent <select
      value={pageState.agentID}
      disabled={working}
      onchange={(event) => {
        enrollment.clearInvitation();
        patch({ agentID: event.currentTarget.value });
      }}
      required
    >
      <option value="">Select an agent</option>
      {#each (agents.data ?? []).filter((item) => item.revision_id && !item.retired) as item (item.id)}
        <option value={item.id}>{item.name}</option>
      {/each}
    </select>
  </label>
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
