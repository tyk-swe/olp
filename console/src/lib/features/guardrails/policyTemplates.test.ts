import { describe, expect, it } from 'vitest';
import type { Definition } from '#lib/domain/guardrails/api.js';
import { PII_CATEGORIES, SECRET_CATEGORIES } from './definitionDraft';
import {
  buildPolicyDraftFromTemplate,
  findMatchingDefinition,
  POLICY_TEMPLATES,
  resolveTemplateChecks
} from './policyTemplates';

function makeDefinition(overrides: Partial<Definition> = {}): Definition {
  return {
    id: 'def-1',
    project_id: 'project-a',
    name: 'Baseline PII check',
    type: 'builtin.pii',
    etag: 'etag-1',
    revision_id: 'rev-1',
    active_revision_id: 'rev-1',
    revision: 1,
    retired_at: null,
    configuration: { categories: ['pii.email', 'pii.phone'] },
    timeout_ms: 1000,
    on_error: 'fail_closed',
    ...overrides
  };
}

describe('policyTemplates catalog and helpers', () => {
  it('defines all five starter templates with valid built-in PII and secret categories', () => {
    expect(POLICY_TEMPLATES.map((template) => template.id)).toEqual([
      'baseline-pii',
      'strict-pii',
      'secret-leak',
      'full-dlp',
      'agent-tool-guard'
    ]);

    const piiSet = new Set<string>(PII_CATEGORIES);
    const secretSet = new Set<string>(SECRET_CATEGORIES);

    for (const template of POLICY_TEMPLATES) {
      const checkKeys = new Set(template.checks.map((check) => check.key));
      expect(template.checks.length).toBeGreaterThan(0);
      expect(template.entries.length).toBeGreaterThan(0);
      for (const entry of template.entries) {
        expect(checkKeys.has(entry.checkKey)).toBe(true);
      }
      for (const check of template.checks) {
        if (check.type === 'builtin.pii') {
          const categories = check.configuration.categories as string[];
          expect(categories.length).toBeGreaterThan(0);
          for (const category of categories) {
            expect(piiSet.has(category)).toBe(true);
          }
        }
        if (check.type === 'builtin.secrets') {
          const categories = check.configuration.categories as string[];
          expect(categories.length).toBeGreaterThan(0);
          for (const category of categories) {
            expect(secretSet.has(category)).toBe(true);
          }
        }
      }
    }

    const strictPii = POLICY_TEMPLATES.find((t) => t.id === 'strict-pii')!;
    expect(strictPii.checks[0].configuration.categories).toEqual([...PII_CATEGORIES]);

    const secretLeak = POLICY_TEMPLATES.find((t) => t.id === 'secret-leak')!;
    expect(secretLeak.checks[0].configuration.categories).toEqual([...SECRET_CATEGORIES]);

    const fullDlp = POLICY_TEMPLATES.find((t) => t.id === 'full-dlp')!;
    expect(fullDlp.checks.map((c) => c.type)).toEqual(['builtin.pii', 'builtin.secrets']);
    expect(fullDlp.checks[0].configuration.categories).toEqual([...PII_CATEGORIES]);
    expect(fullDlp.checks[1].configuration.categories).toEqual([...SECRET_CATEGORIES]);
  });

  it('matches project-scoped non-retired checks case-insensitively by name and type', () => {
    const baseline = POLICY_TEMPLATES.find((t) => t.id === 'baseline-pii')!;
    const check = baseline.checks[0];

    const retired = makeDefinition({ id: 'retired', retired_at: '2026-01-01T00:00:00Z' });
    const otherProject = makeDefinition({ id: 'other-proj', project_id: 'project-b' });
    const wrongType = makeDefinition({ id: 'wrong-type', type: 'builtin.secrets' });
    const draftMatch = makeDefinition({
      id: 'draft-match',
      name: '  baseline pii check  ',
      active_revision_id: null,
      revision_id: 'rev-draft'
    });
    const activeMatch = makeDefinition({
      id: 'active-match',
      name: 'BASELINE PII CHECK',
      active_revision_id: 'rev-active',
      revision_id: 'rev-2'
    });

    expect(findMatchingDefinition(check, 'project-a', [retired, otherProject, wrongType])).toBeNull();
    expect(findMatchingDefinition(check, 'project-a', [draftMatch])?.id).toBe('draft-match');
    expect(findMatchingDefinition(check, 'project-a', [draftMatch, activeMatch])?.id).toBe('active-match');
  });

  it('does not reuse a namesake with weaker or unknown active settings', () => {
    for (const override of [
      { on_error: 'fail_open' as const },
      { configuration: { categories: ['pii.email'] } },
      { active_revision_id: 'older' },
      { type: 'builtin.secrets' as const }
    ]) {
      const [status] = resolveTemplateChecks(POLICY_TEMPLATES[0], 'project-a', [makeDefinition(override)]);
      expect(status.status).toBe('conflict');
    }
  });

  it('marks checks as ready or missing per project and builds a pre-filled PolicyDraft', () => {
    const fullDlp = POLICY_TEMPLATES.find((t) => t.id === 'full-dlp')!;
    const strictCheck = makeDefinition({
      id: 'strict-1',
      name: 'Strict PII check',
      type: 'builtin.pii',
      configuration: { categories: [...PII_CATEGORIES].reverse() },
      revision_id: 'strict-rev-active',
      active_revision_id: 'strict-rev-active'
    });
    const secretCheck = makeDefinition({
      id: 'secret-1',
      name: 'Secret leak check',
      type: 'builtin.secrets',
      revision_id: 'secret-rev-1',
      active_revision_id: null
    });

    const statuses = resolveTemplateChecks(fullDlp, 'project-a', [strictCheck]);
    expect(statuses.map((item) => ({ key: item.check.key, status: item.status }))).toEqual([
      { key: 'strict-pii', status: 'ready' },
      { key: 'secret-leak', status: 'missing' }
    ]);

    const resolved: Record<string, Definition> = { 'strict-pii': strictCheck, 'secret-leak': secretCheck };
    const draft = buildPolicyDraftFromTemplate(fullDlp, 'project-a', resolved);
    expect(draft).toEqual({
      name: 'Full data-loss prevention',
      project: 'project-a',
      entries: [
        {
          guardrail_id: 'strict-1',
          revision_id: 'strict-rev-active',
          phase: 'input',
          action: 'redact',
          monitor: false,
          mandatory: true
        },
        {
          guardrail_id: 'strict-1',
          revision_id: 'strict-rev-active',
          phase: 'output',
          action: 'redact',
          monitor: false,
          mandatory: true
        },
        {
          guardrail_id: 'secret-1',
          revision_id: 'secret-rev-1',
          phase: 'input',
          action: 'block',
          monitor: false,
          mandatory: true
        },
        {
          guardrail_id: 'secret-1',
          revision_id: 'secret-rev-1',
          phase: 'output',
          action: 'block',
          monitor: false,
          mandatory: true
        }
      ]
    });
  });
});
