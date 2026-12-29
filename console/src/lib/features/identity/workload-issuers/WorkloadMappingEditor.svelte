<script lang="ts">
  import { tick } from 'svelte';
  import Advanced from '#lib/components/Advanced.svelte';
  import Button from '#lib/components/Button.svelte';
  import CheckField from '#lib/components/CheckField.svelte';
  import EntityPicker from '#lib/components/EntityPicker.svelte';
  import FormField from '#lib/components/FormField.svelte';
  import InputField from '#lib/components/InputField.svelte';
  import JsonField from '#lib/components/JsonField.svelte';
  import { focusAfterRemoval } from '#lib/a11y/focusHandoff.js';
  import { FIELDS } from '#lib/copy/glossary.js';
  import { limitTemplateOptions, projectOptions, routeGroupOptions } from '#lib/domain/options.js';
  import { isJsonObject, parseJson } from '#lib/editing/json.js';
  import type { components } from '#lib/management/schema.js';
  import { defaultIssuerMappings } from './api';

  type WorkloadScope = components['schemas']['WorkloadMapping']['scopes'][number];

  const WORKLOAD_SCOPES: readonly { value: WorkloadScope; label: string }[] = [
    { value: 'inference', label: 'Inference' },
    { value: 'models_read', label: 'Models read' },
    { value: 'guardrails', label: 'Guardrails' },
    { value: 'tools', label: 'Tools' },
    { value: 'agents', label: 'Agents' },
    { value: 'traces_write', label: 'Traces write' },
    { value: 'delegate', label: 'Delegate' }
  ];

  const CLAIM_PRESETS = ['/repository', '/ref', '/sub', '/kubernetes.io/namespace'] as const;

  const STRUCTURED_KEYS = new Set([
    'name',
    'match',
    'project_id',
    'limit_template',
    'route_groups',
    'scopes',
    'allow_provider_state'
  ]);

  type MatchRow = { id: number; key: string; value: string };

  type MappingCard = {
    id: number;
    name: string;
    matches: MatchRow[];
    extraMatches: Record<string, unknown>;
    projectId: string;
    limitTemplate: string;
    routeGroupsText: string;
    scopes: string[];
    allowProviderState: boolean;
    extra: Record<string, unknown>;
  };

  let {
    value = $bindable('[]'),
    projectId = '',
    disabled = false,
    error
  }: { value?: string; projectId?: string; disabled?: boolean; error?: string } = $props();

  const uid = $props.id();
  let nextCardId = 1;
  let nextMatchId = 1;
  let cards = $state<MappingCard[]>([]);
  let lastSyncedJson = '';
  let containerEl = $state<HTMLElement>();

  function ruleCard(cardId: number): HTMLElement | null {
    return (
      Array.from(containerEl?.querySelectorAll<HTMLElement>('.rule-card') ?? []).find(
        (el) => el.dataset.cardId === String(cardId)
      ) ?? null
    );
  }

  function parseMappingsArray(jsonText: string): Record<string, unknown>[] | null {
    if (!jsonText.trim()) return [];
    const parsed = parseJson(jsonText);
    if (!parsed.ok || !Array.isArray(parsed.value)) return null;
    if (!parsed.value.every((entry) => isJsonObject(entry))) return null;
    return parsed.value as Record<string, unknown>[];
  }

  const parsedEntries = $derived(parseMappingsArray(value));
  const invalidJson = $derived(parsedEntries === null);

  function toCard(entry: Record<string, unknown>, existing?: MappingCard): MappingCard {
    const rawMatch = isJsonObject(entry.match) ? entry.match : {};
    const existingMatchesByKey = new Map(existing?.matches.map((row) => [row.key, row]) ?? []);
    const matches: MatchRow[] = [];
    const extraMatches: Record<string, unknown> = {};
    for (const [k, v] of Object.entries(rawMatch)) {
      if (typeof v === 'string') {
        const prev = existingMatchesByKey.get(k);
        matches.push({ id: prev?.id ?? nextMatchId++, key: k, value: v });
      } else {
        extraMatches[k] = v;
      }
    }

    const extra: Record<string, unknown> = {};
    for (const [k, v] of Object.entries(entry)) {
      if (!STRUCTURED_KEYS.has(k)) extra[k] = v;
    }

    const routeGroups = Array.isArray(entry.route_groups)
      ? entry.route_groups.filter((item): item is string => typeof item === 'string')
      : [];

    const scopes = Array.isArray(entry.scopes)
      ? entry.scopes.filter((item): item is string => typeof item === 'string')
      : [];

    return {
      id: existing?.id ?? nextCardId++,
      name: typeof entry.name === 'string' ? entry.name : '',
      matches,
      extraMatches,
      projectId: typeof entry.project_id === 'string' ? entry.project_id : '',
      limitTemplate: typeof entry.limit_template === 'string' ? entry.limit_template : '',
      routeGroupsText: routeGroups.join(', '),
      scopes,
      allowProviderState: entry.allow_provider_state === true,
      extra
    };
  }

  function syncCardsFromJson(jsonText: string) {
    const entries = parseMappingsArray(jsonText);
    if (!entries) return;
    cards = entries.map((entry, index) => toCard(entry, cards[index]));
  }

  $effect(() => {
    if (value !== lastSyncedJson) {
      lastSyncedJson = value;
      syncCardsFromJson(value);
    }
  });

  function serializeCards(nextCards: MappingCard[]): string {
    const entries = nextCards.map((card) => {
      const match: Record<string, unknown> = { ...card.extraMatches };
      for (const row of card.matches) {
        const key = row.key.trim();
        if (key) match[key] = row.value;
      }
      const routeGroups = card.routeGroupsText
        .split(',')
        .map((item) => item.trim())
        .filter(Boolean);
      return {
        name: card.name,
        match,
        project_id: card.projectId,
        limit_template: card.limitTemplate,
        route_groups: routeGroups,
        scopes: [...card.scopes],
        allow_provider_state: card.allowProviderState,
        ...card.extra
      };
    });
    return JSON.stringify(entries, null, 2);
  }

  function commitCards(nextCards: MappingCard[]) {
    cards = nextCards;
    const serialized = serializeCards(nextCards);
    lastSyncedJson = serialized;
    value = serialized;
  }

  function addMapping() {
    const nextCard: MappingCard = {
      id: nextCardId++,
      name: `rule-${cards.length + 1}`,
      matches: [{ id: nextMatchId++, key: '/sub', value: '' }],
      extraMatches: {},
      projectId: '',
      limitTemplate: 'worker',
      routeGroupsText: 'generation',
      scopes: ['inference'],
      allowProviderState: false,
      extra: { end_user_claim: null }
    };
    commitCards([...cards, nextCard]);
  }

  function removeMapping(id: number, index: number, origin?: Element | null) {
    commitCards(cards.filter((card) => card.id !== id));
    void focusAfterRemoval({
      index,
      origin,
      getItems: () => containerEl?.querySelectorAll<HTMLButtonElement>('[data-remove-rule]'),
      fallback: () => containerEl?.querySelector<HTMLButtonElement>('[data-add-rule]')
    });
  }

  function moveMapping(index: number, delta: -1 | 1) {
    const target = index + delta;
    if (target < 0 || target >= cards.length) return;
    const next = [...cards];
    const [moved] = next.splice(index, 1);
    next.splice(target, 0, moved);
    commitCards(next);
  }

  function updateCard(id: number, updater: (card: MappingCard) => MappingCard) {
    commitCards(cards.map((card) => (card.id === id ? updater(card) : card)));
  }

  function toggleScope(cardId: number, scope: WorkloadScope, checked: boolean) {
    updateCard(cardId, (card) => {
      const has = card.scopes.includes(scope);
      if (checked && !has) return { ...card, scopes: [...card.scopes, scope] };
      if (!checked && has) return { ...card, scopes: card.scopes.filter((item) => item !== scope) };
      return card;
    });
  }

  function addMatchRow(cardId: number) {
    cards = cards.map((card) =>
      card.id === cardId ? { ...card, matches: [...card.matches, { id: nextMatchId++, key: '', value: '' }] } : card
    );
  }

  async function insertClaimPreset(cardId: number, pointer: string) {
    const card = cards.find((item) => item.id === cardId);
    if (!card) return;
    const existing = card.matches.find((row) => row.key.trim() === pointer);
    let targetMatchId: number;
    if (existing) {
      targetMatchId = existing.id;
    } else {
      const emptyRow = card.matches.find((row) => row.key.trim() === '');
      if (emptyRow) {
        targetMatchId = emptyRow.id;
        updateCard(cardId, (current) => ({
          ...current,
          matches: current.matches.map((row) => (row.id === emptyRow.id ? { ...row, key: pointer } : row))
        }));
      } else {
        targetMatchId = nextMatchId++;
        updateCard(cardId, (current) => ({
          ...current,
          matches: [...current.matches, { id: targetMatchId, key: pointer, value: '' }]
        }));
      }
    }
    await tick();
    document.getElementById(`${uid}-val-${targetMatchId}`)?.focus();
  }

  function updateMatchRow(cardId: number, matchId: number, patch: Partial<Pick<MatchRow, 'key' | 'value'>>) {
    updateCard(cardId, (card) => ({
      ...card,
      matches: card.matches.map((row) => (row.id === matchId ? { ...row, ...patch } : row))
    }));
  }

  function removeMatchRow(cardId: number, matchId: number, matchIndex: number, origin?: Element | null) {
    updateCard(cardId, (card) => ({ ...card, matches: card.matches.filter((row) => row.id !== matchId) }));
    void focusAfterRemoval({
      index: matchIndex,
      origin,
      getItems: () => ruleCard(cardId)?.querySelectorAll<HTMLButtonElement>('[data-remove-match]'),
      fallback: () => ruleCard(cardId)?.querySelector<HTMLButtonElement>('[data-add-match]')
    });
  }
</script>

<div class="workload-mappings">
  <section class="mappings-container" aria-labelledby="{uid}-heading" bind:this={containerEl}>
    <div class="section-header">
      <h3 id="{uid}-heading">Claim mappings</h3>
      <p class="section-hint">{FIELDS.claimMappings.hint}</p>
    </div>

    {#if invalidJson}
      <p class="section-hint">Fix the JSON in Edit as JSON to resume editing fields here.</p>
    {:else}
      {#if cards.length > 0}
        <div class="card-list">
          {#each cards as card, index (card.id)}
            {@const cardProjectId = (card.projectId || projectId).trim()}
            <article class="rule-card" aria-label="Mapping rule {index + 1}" data-card-id={card.id}>
              <div class="rule-card-header">
                <strong>Rule {index + 1}{card.name ? `: ${card.name}` : ''}</strong>
                <div class="rule-card-actions">
                  <Button
                    small
                    variant="quiet"
                    disabled={disabled || index === 0}
                    onclick={() => moveMapping(index, -1)}
                  >
                    Move up<span class="sr-only">{` for rule ${index + 1}`}</span>
                  </Button>
                  <Button
                    small
                    variant="quiet"
                    disabled={disabled || index === cards.length - 1}
                    onclick={() => moveMapping(index, 1)}
                  >
                    Move down<span class="sr-only">{` for rule ${index + 1}`}</span>
                  </Button>
                  <Button
                    small
                    variant="quiet"
                    data-remove-rule
                    {disabled}
                    aria-label="Remove rule {index + 1}"
                    onclick={(event) => removeMapping(card.id, index, event.currentTarget)}
                  >
                    Remove
                  </Button>
                </div>
              </div>

              <div class="rule-grid">
                <InputField
                  label="Rule name"
                  value={card.name}
                  {disabled}
                  placeholder="build"
                  oninput={(event) => updateCard(card.id, (c) => ({ ...c, name: event.currentTarget.value }))}
                />
                <FormField label="Project">
                  {#snippet control(attributes)}
                    <EntityPicker
                      {...attributes}
                      source={projectOptions}
                      emptyLabel="Choose a project"
                      placeholder="Search projects…"
                      allowCustom
                      {disabled}
                      manualLabel="Enter project ID"
                      manualPlaceholder="00000000-0000-0000-0000-000000000000"
                      value={card.projectId}
                      onchange={(next) => updateCard(card.id, (c) => ({ ...c, projectId: next }))}
                    />
                  {/snippet}
                </FormField>
                {#if cardProjectId}
                  <FormField label="Limit template">
                    {#snippet control(attributes)}
                      {#key cardProjectId}
                        <EntityPicker
                          {...attributes}
                          source={limitTemplateOptions(cardProjectId)}
                          emptyLabel="Choose a limit template"
                          placeholder="worker"
                          allowCustom
                          {disabled}
                          manualLabel="Enter template name"
                          manualPlaceholder="Template name"
                          value={card.limitTemplate}
                          onchange={(next) => updateCard(card.id, (c) => ({ ...c, limitTemplate: next }))}
                        />
                      {/key}
                    {/snippet}
                  </FormField>
                {:else}
                  <InputField
                    label="Limit template"
                    value={card.limitTemplate}
                    {disabled}
                    placeholder="worker"
                    oninput={(event) =>
                      updateCard(card.id, (c) => ({ ...c, limitTemplate: event.currentTarget.value }))}
                  />
                {/if}
                {#if cardProjectId}
                  <FormField label="Route groups">
                    {#snippet control(attributes)}
                      {#key cardProjectId}
                        <EntityPicker
                          {...attributes}
                          multiple
                          allowCustom
                          source={routeGroupOptions(cardProjectId)}
                          emptyLabel="Search route groups…"
                          placeholder="Search route groups…"
                          manualLabel="Enter route group names"
                          manualPlaceholder="generation, embeddings"
                          {disabled}
                          value={card.routeGroupsText}
                          onchange={(next) => updateCard(card.id, (c) => ({ ...c, routeGroupsText: next }))}
                        />
                      {/key}
                    {/snippet}
                  </FormField>
                {:else}
                  <InputField
                    label="Route groups"
                    value={card.routeGroupsText}
                    {disabled}
                    placeholder="generation, embeddings"
                    oninput={(event) =>
                      updateCard(card.id, (c) => ({ ...c, routeGroupsText: event.currentTarget.value }))}
                  />
                {/if}
              </div>

              <div class="matches-section" role="group" aria-labelledby="{uid}-matches-{card.id}">
                <p class="group-heading" id="{uid}-matches-{card.id}">Claim matches</p>
                <div class="claim-presets" role="group" aria-label="Common claim pointers for rule {index + 1}">
                  {#each CLAIM_PRESETS as preset (preset)}
                    <button
                      type="button"
                      class="claim-preset-chip"
                      data-claim-preset={preset}
                      {disabled}
                      onclick={() => void insertClaimPreset(card.id, preset)}
                    >
                      + {preset}<span class="sr-only">{` for rule ${index + 1}`}</span>
                    </button>
                  {/each}
                </div>
                {#if card.matches.length > 0}
                  <div class="match-rows">
                    <div class="match-headers" aria-hidden="true">
                      <span>Claim pointer</span>
                      <span>Expected value</span>
                      <span class="match-header-spacer"></span>
                    </div>
                    {#each card.matches as row, matchIndex (row.id)}
                      <div class="match-row">
                        <div class="match-input">
                          <label class="sr-only" for="{uid}-ptr-{row.id}">
                            Rule {index + 1} claim pointer {matchIndex + 1}
                          </label>
                          <input
                            id="{uid}-ptr-{row.id}"
                            class="mono"
                            type="text"
                            placeholder="/repository"
                            spellcheck="false"
                            {disabled}
                            value={row.key}
                            oninput={(event) => updateMatchRow(card.id, row.id, { key: event.currentTarget.value })}
                          />
                        </div>
                        <div class="match-input">
                          <label class="sr-only" for="{uid}-val-{row.id}">
                            Rule {index + 1} expected value {matchIndex + 1}
                          </label>
                          <input
                            id="{uid}-val-{row.id}"
                            class="mono"
                            type="text"
                            placeholder="example/repository"
                            spellcheck="false"
                            {disabled}
                            value={row.value}
                            oninput={(event) => updateMatchRow(card.id, row.id, { value: event.currentTarget.value })}
                          />
                        </div>
                        <Button
                          small
                          variant="quiet"
                          data-remove-match
                          {disabled}
                          aria-label="Remove match {row.key || matchIndex + 1} from rule {index + 1}"
                          onclick={(event) => removeMatchRow(card.id, row.id, matchIndex, event.currentTarget)}
                        >
                          Remove
                        </Button>
                      </div>
                    {/each}
                  </div>
                {:else}
                  <p class="section-hint">No claim pointers set — matches all verified subjects.</p>
                {/if}
                <div class="match-actions">
                  <Button
                    small
                    data-add-match
                    {disabled}
                    srContext={`for rule ${index + 1}`}
                    onclick={() => addMatchRow(card.id)}
                  >
                    Add claim match
                  </Button>
                </div>
              </div>

              <fieldset class="scopes-fieldset" {disabled}>
                <legend>Scopes</legend>
                <div class="scopes-grid">
                  {#each WORKLOAD_SCOPES as scope (scope.value)}
                    <CheckField
                      label={scope.label}
                      checked={card.scopes.includes(scope.value)}
                      onchange={(event) => toggleScope(card.id, scope.value, event.currentTarget.checked)}
                    />
                  {/each}
                </div>
              </fieldset>

              <CheckField
                label="Allow provider state"
                checked={card.allowProviderState}
                {disabled}
                onchange={(event) =>
                  updateCard(card.id, (c) => ({ ...c, allowProviderState: event.currentTarget.checked }))}
              />
            </article>
          {/each}
        </div>
      {/if}
      <div class="list-actions">
        <Button small data-add-rule {disabled} onclick={addMapping}>+ Add mapping</Button>
      </div>
    {/if}
  </section>

  <Advanced defer={false} label="Edit as JSON" open={invalidJson || Boolean(error)}>
    <JsonField
      label={FIELDS.claimMappings.label}
      rootType="array"
      required
      rows={17}
      hint={FIELDS.claimMappings.hint}
      template={() => JSON.stringify(defaultIssuerMappings, null, 2)}
      {error}
      {disabled}
      bind:value
    />
  </Advanced>
</div>

<style>
  .workload-mappings {
    display: grid;
    gap: 0.75rem;
  }

  .mappings-container {
    display: grid;
    gap: 0.875rem;
  }

  .section-header {
    display: grid;
    gap: 0.25rem;
  }

  .section-header h3 {
    margin: 0;
    font-size: var(--text-body-sm);
    font-weight: 600;
  }

  .section-hint {
    margin: 0;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
  }

  .card-list {
    display: grid;
    gap: 0.875rem;
  }

  .rule-card {
    display: grid;
    gap: 0.875rem;
    padding: 1rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-card);
    background: var(--surface);
  }

  .rule-card-header {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
  }

  .rule-card-actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.25rem;
  }

  .rule-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(14rem, 1fr));
    gap: 0.75rem;
  }

  .matches-section {
    display: grid;
    gap: 0.5rem;
  }

  .group-heading {
    margin: 0;
    font-size: var(--text-body-sm);
    font-weight: 500;
  }

  .claim-presets {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.375rem;
  }

  .claim-preset-chip {
    display: inline-flex;
    align-items: center;
    padding: 0.25rem 0.625rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-pill);
    background: var(--surface-subtle);
    color: var(--foreground-muted);
    font-family: var(--font-mono);
    font-size: var(--text-caption);
    line-height: 1.35;
    cursor: pointer;
    transition:
      background-color var(--duration-press) var(--ease-out),
      border-color var(--duration-press) var(--ease-out),
      color var(--duration-press) var(--ease-out);
  }

  .claim-preset-chip:hover:not(:disabled) {
    border-color: var(--border-strong);
    background: var(--surface-hover);
    color: var(--foreground);
  }

  .claim-preset-chip:focus-visible {
    outline: 2px solid var(--focus);
    outline-offset: 2px;
  }

  .claim-preset-chip:disabled {
    opacity: 0.55;
    cursor: not-allowed;
  }

  .match-rows {
    display: grid;
    gap: 0.5rem;
  }

  .match-headers {
    display: grid;
    grid-template-columns: minmax(8rem, 1fr) minmax(10rem, 1.4fr) auto;
    align-items: center;
    gap: 0.5rem;
    color: var(--foreground-muted);
    font-size: var(--text-caption);
    font-weight: 600;
    letter-spacing: 0.04em;
    text-transform: uppercase;
  }

  .match-header-spacer {
    min-width: 4rem;
  }

  .match-row {
    display: grid;
    grid-template-columns: minmax(8rem, 1fr) minmax(10rem, 1.4fr) auto;
    align-items: center;
    gap: 0.5rem;
  }

  .match-input input {
    width: 100%;
    min-width: 0;
  }

  .match-actions,
  .list-actions {
    display: flex;
    justify-content: flex-start;
  }

  .scopes-fieldset {
    display: grid;
    gap: 0.5rem;
    margin: 0;
    padding: 0;
    border: 0;
  }

  .scopes-fieldset legend {
    margin-bottom: 0.25rem;
    font-size: var(--text-body-sm);
    font-weight: 500;
  }

  .scopes-grid {
    display: flex;
    flex-wrap: wrap;
    gap: 0.5rem 1.25rem;
  }

  @media (max-width: 36rem) {
    .match-headers {
      display: none;
    }

    .match-row {
      grid-template-columns: minmax(0, 1fr);
    }
  }
</style>
