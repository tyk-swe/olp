<script lang="ts">
  import { untrack } from 'svelte';
  import Button from '#lib/components/Button.svelte';
  import QueryError from '#lib/components/QueryError.svelte';
  import type { CreateQueryResult } from '@tanstack/svelte-query';
  import FormDialog from '#lib/components/FormDialog.svelte';
  import FormErrorSummary from '#lib/components/FormErrorSummary.svelte';
  import SelectField from '#lib/components/SelectField.svelte';
  import StatusBadge from '#lib/components/StatusBadge.svelte';
  import type { Definition } from '#lib/domain/guardrails/api.js';
  import type { ProjectMembership } from '#lib/domain/projects/api.js';
  import { useAction } from '#lib/editing/action.svelte.js';
  import { errorMessage } from '#lib/management/http.js';
  import { useRole } from '#lib/session/useRole.svelte.js';
  import { activateDefinition, saveDefinition } from './api';
  import type { PolicyDraft } from './policyDraft';
  import {
    buildPolicyDraftFromTemplate,
    POLICY_TEMPLATES,
    resolveTemplateChecks,
    type PolicyTemplate
  } from './policyTemplates';

  let {
    definitions,
    projects,
    initialProject = '',
    refresh,
    onSelect,
    onClose
  }: {
    definitions: readonly Definition[];
    projects: CreateQueryResult<ProjectMembership[]>;
    initialProject?: string;
    refresh: (current: () => boolean) => Promise<void>;
    onSelect: (draft: PolicyDraft) => void;
    onClose: () => void;
  } = $props();

  const access = useRole();
  const provisionAction = useAction();
  const globalScope = $derived(access.globalScope);
  const projectsPending = $derived(projects.isPending);
  const writableProjects = $derived(
    (projects.data ?? []).filter((membership) => globalScope || membership.role === 'manager')
  );
  const projectOptions = $derived(
    writableProjects.map((membership) => ({ value: membership.id, label: membership.name }))
  );

  let selectedProject = $state(untrack(() => initialProject));

  $effect(() => {
    if (projectsPending) return;
    if (!writableProjects.length) {
      selectedProject = '';
      return;
    }
    if (!writableProjects.some((project) => project.id === selectedProject)) {
      selectedProject = writableProjects[0].id;
    }
  });

  const busy = $derived(provisionAction.busy);
  const activeTemplateId = $derived(provisionAction.key);
  const canProvision = $derived(
    !projectsPending && !projects.isError && writableProjects.some((project) => project.id === selectedProject)
  );
  const emptyProjectsHint = $derived(
    !projectsPending && !projects.isError && !writableProjects.length
      ? globalScope
        ? 'No project exists yet. Create a project before using policy templates.'
        : 'Your project memberships are read-only. A project manager membership is required to use policy templates.'
      : ''
  );

  const templatesWithStatus = $derived(
    POLICY_TEMPLATES.map((template) => ({
      template,
      checks: resolveTemplateChecks(template, selectedProject, definitions)
    }))
  );

  async function useTemplate(template: PolicyTemplate) {
    if (!canProvision || busy) return;
    const projectId = selectedProject;
    const statuses = resolveTemplateChecks(template, projectId, definitions);
    if (statuses.some((item) => item.status === 'conflict')) return;
    await provisionAction.run(
      async (signal) => {
        const resolved: Record<string, Definition> = {};
        let createdAny = false;
        try {
          for (const item of statuses) {
            signal.throwIfAborted();
            if (item.definition) {
              resolved[item.check.key] = item.definition;
              continue;
            }
            const created = await saveDefinition(
              null,
              projectId,
              item.check.type,
              {
                name: item.check.name,
                configuration: item.check.configuration,
                timeout_ms: item.check.timeout_ms,
                on_error: item.check.on_error
              },
              crypto.randomUUID()
            );
            createdAny = true;
            signal.throwIfAborted();
            await activateDefinition(created, crypto.randomUUID());
            resolved[item.check.key] = {
              ...created,
              active_revision_id: created.active_revision_id || created.revision_id
            };
          }
          return { draft: buildPolicyDraftFromTemplate(template, projectId, resolved), createdAny };
        } catch (cause) {
          if (createdAny && !signal.aborted) {
            try {
              await refresh(() => !signal.aborted);
            } catch {
              // Keep the original provisioning error visible.
            }
          }
          throw cause;
        }
      },
      async ({ draft, createdAny }, current) => {
        if (!current()) return;
        if (createdAny) {
          await refresh(current);
        }
        if (current()) {
          onSelect(draft);
        }
      },
      { key: template.id, failure: (cause) => errorMessage(cause) }
    );
  }
</script>

<FormDialog title="Policy templates" placement="side" size="wide" dirty={false} {busy} {onClose}>
  <div class="stack">
    <p class="section-help">
      Using a template creates and activates missing checks in this project, then opens a policy draft for review.
      Existing checks are never modified.
    </p>
    <QueryError query={projects} title="Projects didn’t load" />
    <SelectField
      label="Project"
      placeholder={projectsPending ? 'Loading projects…' : 'Choose a project'}
      disabled={busy || projectsPending || !writableProjects.length}
      options={projectOptions}
      bind:value={selectedProject}
    />

    {#if emptyProjectsHint}
      <p class="empty-hint">{emptyProjectsHint}</p>
    {/if}

    <FormErrorSummary message={provisionAction.error} />

    <div class="template-list">
      {#each templatesWithStatus as { template, checks } (template.id)}
        {@const conflict = checks.some((item) => item.status === 'conflict')}
        <article class="card template-card">
          <div class="template-header">
            <h3>{template.title}</h3>
            <p class="template-description">{template.description}</p>
          </div>
          <ul class="check-list">
            {#each checks as item (item.check.key)}
              <li class="check-row">
                <span class="check-label">
                  {item.check.name}
                  <span class="check-meta">({item.summary})</span>
                </span>
                <StatusBadge
                  label={item.status === 'conflict'
                    ? 'Review settings'
                    : item.status === 'ready'
                      ? 'Ready'
                      : 'Will create'}
                  tone={item.status === 'ready' ? 'success' : 'warning'}
                />
              </li>
            {/each}
          </ul>
          {#if conflict}
            <p class="section-help">
              A check with this name has different settings or an older active revision. Review the check or rename it
              before using this template.
            </p>
          {/if}
          <div class="template-actions">
            <Button
              variant="primary"
              busy={busy && activeTemplateId === template.id}
              disabled={conflict || !canProvision || (busy && activeTemplateId !== template.id)}
              srContext={template.title}
              onclick={() => useTemplate(template)}
            >
              Use template
            </Button>
          </div>
        </article>
      {/each}
    </div>
  </div>
</FormDialog>

<style>
  .empty-hint {
    margin: 0;
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
  }

  .template-list {
    display: grid;
    gap: 0.875rem;
  }

  .template-card {
    display: grid;
    gap: 0.875rem;
    padding: var(--pad-card);
  }

  .template-header {
    display: grid;
    gap: 0.25rem;
  }

  .template-description {
    margin: 0;
    color: var(--foreground-muted);
    font-size: var(--text-body-sm);
  }

  .check-list {
    display: grid;
    gap: 0.5rem;
    margin: 0;
    padding: 0;
    list-style: none;
  }

  .check-row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    padding: 0.5rem 0.75rem;
    border: 1px solid var(--border);
    border-radius: var(--radius-field);
    background: var(--surface-subtle);
    font-size: var(--text-body-sm);
  }

  .check-label {
    min-width: 0;
    color: var(--foreground);
  }

  .check-meta {
    color: var(--foreground-muted);
  }

  .template-actions {
    display: flex;
    justify-content: flex-end;
  }
</style>
