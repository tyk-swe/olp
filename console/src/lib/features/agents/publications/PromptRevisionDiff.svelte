<script lang="ts">
  import { createQuery } from '@tanstack/svelte-query';
  import Button from '#lib/components/Button.svelte';
  import InlineQueryError from '#lib/components/InlineQueryError.svelte';
  import QueryTable from '#lib/components/QueryTable.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import Skeleton from '#lib/components/Skeleton.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import { publicationKeys } from '#lib/domain/publications/api.js';
  import { formatDate } from '#lib/format.js';
  import { diffPromptDefinitions } from './promptDiff.js';
  import { getRevision, type PromptDefinition, type RevisionSummary } from './publicationApi.js';

  const DRAFT_VALUE = '__draft__';

  let {
    publicationId,
    revisions,
    draftPrompt
  }: { publicationId: string; revisions: readonly RevisionSummary[]; draftPrompt: PromptDefinition | undefined } =
    $props();

  const headingID = $props.id();

  const productionRevision = $derived(revisions.find((item) => item.labels.includes('production')));
  const stagingRevision = $derived(revisions.find((item) => item.labels.includes('staging')));

  const defaultLeft = $derived(productionRevision?.id ?? revisions[1]?.id ?? revisions[0]?.id ?? '');
  const defaultRight = $derived(productionRevision ? DRAFT_VALUE : (revisions[0]?.id ?? DRAFT_VALUE));

  let selectedLeft = $state('');
  let selectedRight = $state('');

  const leftId = $derived(
    selectedLeft && revisions.some((item) => item.id === selectedLeft) ? selectedLeft : defaultLeft
  );
  const rightId = $derived(
    selectedRight && (selectedRight === DRAFT_VALUE || revisions.some((item) => item.id === selectedRight))
      ? selectedRight
      : defaultRight
  );

  function revisionLabel(item: RevisionSummary): string {
    const tags = [item.current ? 'current' : '', ...item.labels].filter(Boolean);
    const suffix = tags.length ? ` (${tags.join(', ')})` : '';
    return `${item.id.slice(0, 8)}${suffix} · ${formatDate(item.created_at)}`;
  }

  const leftOptions = $derived(revisions.map((item) => ({ value: item.id, label: revisionLabel(item) })));

  const rightOptions = $derived([
    { value: DRAFT_VALUE, label: 'Current editor draft' },
    ...revisions.map((item) => ({ value: item.id, label: revisionLabel(item) }))
  ]);

  const leftQuery = createQuery(() => ({
    queryKey: publicationKeys.revision('prompts', publicationId, leftId),
    queryFn: ({ signal }) => getRevision('prompts', publicationId, leftId, signal),
    enabled: Boolean(publicationId && leftId),
    notifyOnChangeProps: 'all'
  }));

  const rightQuery = createQuery(() => ({
    queryKey: publicationKeys.revision('prompts', publicationId, rightId),
    queryFn: ({ signal }) => getRevision('prompts', publicationId, rightId, signal),
    enabled: Boolean(publicationId && rightId && rightId !== DRAFT_VALUE),
    notifyOnChangeProps: 'all'
  }));

  const leftPrompt = $derived(leftQuery.data?.definition.prompt);
  const rightPrompt = $derived(rightId === DRAFT_VALUE ? draftPrompt : rightQuery.data?.definition.prompt);

  const leftTitle = $derived(revisions.find((item) => item.id === leftId) ? `Base (${leftId.slice(0, 8)})` : 'Base');
  const rightTitle = $derived(rightId === DRAFT_VALUE ? 'Current draft' : `Target (${rightId.slice(0, 8)})`);

  const loading = $derived(leftQuery.isPending || (rightId !== DRAFT_VALUE && rightQuery.isPending));
  const diff = $derived(leftPrompt && rightPrompt ? diffPromptDefinitions(leftPrompt, rightPrompt) : null);

  function selectPreset(baseId: string) {
    selectedLeft = baseId;
    selectedRight = DRAFT_VALUE;
  }
</script>

<section class="diff-panel stack" aria-labelledby={headingID}>
  <div class="diff-header">
    <h4 id={headingID}>Compare prompt versions</h4>
    {#if productionRevision || stagingRevision}
      <div class="page-actions">
        {#if productionRevision}
          <Button
            small
            variant={leftId === productionRevision.id && rightId === DRAFT_VALUE ? 'primary' : 'secondary'}
            onclick={() => selectPreset(productionRevision.id)}
          >
            Draft vs production
          </Button>
        {/if}
        {#if stagingRevision}
          <Button
            small
            variant={leftId === stagingRevision.id && rightId === DRAFT_VALUE ? 'primary' : 'secondary'}
            onclick={() => selectPreset(stagingRevision.id)}
          >
            Draft vs staging
          </Button>
        {/if}
      </div>
    {/if}
  </div>

  <div class="diff-controls">
    <SelectField
      label="Base version"
      value={leftId}
      options={leftOptions}
      onchange={(event) => {
        selectedLeft = event.currentTarget.value;
      }}
    />
    <SelectField
      label="Target version"
      value={rightId}
      options={rightOptions}
      onchange={(event) => {
        selectedRight = event.currentTarget.value;
      }}
    />
  </div>

  {#if leftQuery.isError}
    <InlineQueryError query={leftQuery} />
  {:else if rightId !== DRAFT_VALUE && rightQuery.isError}
    <InlineQueryError query={rightQuery} />
  {:else if loading}
    <Skeleton rows={4} label="Loading revision comparison…" />
  {:else if diff}
    {#if !diff.hasChanges}
      <p class="section-help">No differences between {leftTitle} and {rightTitle}.</p>
    {/if}

    <div class="stack">
      <h5>Messages</h5>
      {#each diff.messages as entry (entry.index)}
        <article class="diff-card">
          <div class="diff-card-header">
            <strong>Message {entry.index + 1}</strong>
            {#if entry.status === 'unchanged'}
              <StatusBadge label="Unchanged" tone="neutral" />
            {:else if entry.status === 'added'}
              <StatusBadge label="Added" tone="success" />
            {:else if entry.status === 'removed'}
              <StatusBadge label="Removed" tone="danger" />
            {:else}
              <StatusBadge label="Modified" tone="warning" />
            {/if}
          </div>
          <div class="side-by-side">
            <div class="side-column">
              <div class="side-column-title">
                <span>{leftTitle}</span>
                {#if entry.leftRole}
                  <StatusBadge label={entry.leftRole} tone={entry.roleChanged ? 'danger' : 'neutral'} />
                {/if}
              </div>
              {#if entry.leftLines.length}
                <pre class="diff-pre">{#each entry.leftLines as line, idx (idx)}<span
                      class={['diff-line', line.status === 'removed' && 'is-removed']}
                      >{line.status === 'removed' ? '- ' : '  '}{line.text}</span
                    >{/each}</pre>
              {:else}
                <p class="diff-empty">—</p>
              {/if}
            </div>
            <div class="side-column">
              <div class="side-column-title">
                <span>{rightTitle}</span>
                {#if entry.rightRole}
                  <StatusBadge label={entry.rightRole} tone={entry.roleChanged ? 'success' : 'neutral'} />
                {/if}
              </div>
              {#if entry.rightLines.length}
                <pre class="diff-pre">{#each entry.rightLines as line, idx (idx)}<span
                      class={['diff-line', line.status === 'added' && 'is-added']}
                      >{line.status === 'added' ? '+ ' : '  '}{line.text}</span
                    >{/each}</pre>
              {:else}
                <p class="diff-empty">—</p>
              {/if}
            </div>
          </div>
        </article>
      {/each}
    </div>

    <div class="diff-meta-grid">
      <article class="diff-card">
        <h5>Variables</h5>
        <QueryTable
          rows={diff.variables}
          key={(item) => item.name}
          label="Variable differences"
          emptyTitle="No variables declared"
          emptyText="Neither version declares prompt template variables."
          columns={['Variable', leftTitle, rightTitle, 'Change']}
        >
          {#snippet row(item)}
            <td><code>{item.name}</code></td>
            <td>{item.leftType ?? '—'}</td>
            <td>{item.rightType ?? '—'}</td>
            <td>
              {#if item.status === 'added'}
                <StatusBadge label="Added" tone="success" />
              {:else if item.status === 'removed'}
                <StatusBadge label="Removed" tone="danger" />
              {:else}
                <StatusBadge label="Unchanged" tone="neutral" />
              {/if}
            </td>
          {/snippet}
        </QueryTable>
      </article>

      <article class="diff-card">
        <h5>Default parameters</h5>
        <QueryTable
          rows={diff.parameters}
          key={(param) => param.key}
          label="Default parameter differences"
          emptyTitle="No parameters"
          emptyText="No default generation parameters available."
          columns={['Parameter', leftTitle, rightTitle, 'Change']}
        >
          {#snippet row(param)}
            <td>{param.label}</td>
            <td><code>{param.left ?? 'Default'}</code></td>
            <td><code>{param.right ?? 'Default'}</code></td>
            <td>
              <StatusBadge
                label={param.changed ? 'Changed' : 'Unchanged'}
                tone={param.changed ? 'warning' : 'neutral'}
              />
            </td>
          {/snippet}
        </QueryTable>
      </article>
    </div>
  {/if}
</section>

<style>
  .diff-panel {
    padding: var(--pad-card);
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
    background: var(--surface-subtle);
  }
  .diff-header {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-tight);
  }
  .diff-header h4,
  .diff-panel h5 {
    margin: 0;
  }
  .diff-controls {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(15rem, 1fr));
    gap: var(--space);
  }
  .diff-card {
    display: grid;
    gap: var(--space-tight);
    padding: var(--space);
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-card);
    background: var(--surface);
  }
  .diff-card-header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-tight);
  }
  .side-by-side {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: var(--space-tight);
  }
  @media (max-width: 48rem) {
    .side-by-side {
      grid-template-columns: minmax(0, 1fr);
    }
  }
  .side-column {
    display: grid;
    align-content: start;
    gap: 0.375rem;
    min-width: 0;
    padding: var(--space-tight);
    border: 1px solid var(--border-hairline);
    border-radius: var(--radius-item);
    background: var(--surface-subtle);
  }
  .side-column-title {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: var(--space-tight);
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }
  .diff-pre {
    margin: 0;
    padding: 0;
    font-family: var(--font-mono);
    font-size: var(--text-control-sm);
    white-space: pre-wrap;
    overflow-wrap: anywhere;
  }
  .diff-line {
    display: block;
    padding: 0.0625rem 0.25rem;
    border-radius: var(--radius-item);
  }
  .diff-line.is-added {
    background: var(--success-soft);
    color: var(--success);
  }
  .diff-line.is-removed {
    background: var(--danger-soft);
    color: var(--danger);
  }
  .diff-empty {
    margin: 0;
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
  }
  .diff-meta-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(20rem, 1fr));
    gap: var(--space);
  }
</style>
