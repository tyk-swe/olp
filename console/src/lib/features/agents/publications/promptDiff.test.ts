import { describe, expect, it } from 'vitest';
import { diffLines, diffPromptDefinitions } from './promptDiff.js';
import type { PromptDefinition } from './publicationApi.js';

const basePrompt: PromptDefinition = {
  messages: [
    { role: 'system', content: 'You are a helpful assistant.\nBe concise.' },
    { role: 'user', content: 'Hello {{name}}' }
  ],
  variable_schema: {
    type: 'object',
    properties: { name: { type: 'string' } },
    required: ['name'],
    additionalProperties: false
  },
  default_parameters: { temperature: 0.2, max_output_tokens: 512 }
};

describe('diffLines', () => {
  it('identifies unchanged, removed, and added lines', () => {
    const result = diffLines('line 1\nold line\nline 3', 'line 1\nnew line\nline 3\nline 4');
    expect(result.left).toEqual([
      { status: 'unchanged', text: 'line 1' },
      { status: 'removed', text: 'old line' },
      { status: 'unchanged', text: 'line 3' }
    ]);
    expect(result.right).toEqual([
      { status: 'unchanged', text: 'line 1' },
      { status: 'added', text: 'new line' },
      { status: 'unchanged', text: 'line 3' },
      { status: 'added', text: 'line 4' }
    ]);
  });
});

describe('diffPromptDefinitions', () => {
  it('reports no changes for identical prompt definitions', () => {
    const diff = diffPromptDefinitions(basePrompt, structuredClone(basePrompt));
    expect(diff.hasChanges).toBe(false);
    expect(diff.messages.every((entry) => entry.status === 'unchanged')).toBe(true);
    expect(diff.variables.every((entry) => entry.status === 'unchanged')).toBe(true);
    expect(diff.parameters.every((entry) => !entry.changed)).toBe(true);
  });

  it('detects message, variable, and default parameter changes side by side', () => {
    const updated: PromptDefinition = {
      messages: [
        { role: 'system', content: 'You are a helpful assistant.\nAlways cite sources.' },
        { role: 'user', content: 'Hello {{name}} from {{org}}' },
        { role: 'assistant', content: 'How can I help?' }
      ],
      variable_schema: {
        type: 'object',
        properties: { name: { type: 'string' }, org: { type: 'string' } },
        required: ['name', 'org'],
        additionalProperties: false
      },
      default_parameters: { temperature: 0.5, top_p: 0.9, max_output_tokens: 512 }
    };

    const diff = diffPromptDefinitions(basePrompt, updated);
    expect(diff.hasChanges).toBe(true);
    expect(diff.messages).toHaveLength(3);
    expect(diff.messages[0].status).toBe('modified');
    expect(diff.messages[0].leftLines.some((line) => line.status === 'removed' && line.text === 'Be concise.')).toBe(
      true
    );
    expect(
      diff.messages[0].rightLines.some((line) => line.status === 'added' && line.text === 'Always cite sources.')
    ).toBe(true);
    expect(diff.messages[2].status).toBe('added');
    expect(diff.messages[2].rightRole).toBe('assistant');

    expect(diff.variables).toEqual([
      { name: 'name', status: 'unchanged', leftType: 'string', rightType: 'string' },
      { name: 'org', status: 'added', leftType: null, rightType: 'string' }
    ]);

    expect(diff.parameters).toEqual([
      { key: 'temperature', label: 'Temperature', left: '0.2', right: '0.5', changed: true },
      { key: 'top_p', label: 'Top P', left: null, right: '0.9', changed: true },
      { key: 'max_output_tokens', label: 'Maximum output tokens', left: '512', right: '512', changed: false }
    ]);
  });
});
