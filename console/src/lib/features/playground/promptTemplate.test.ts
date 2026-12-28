import { describe, expect, it } from 'vitest';
import {
  buildRenderValues,
  collectPromptVariables,
  extractPromptVariables,
  findMissingRequiredVariables,
  playgroundToPromptDefinition,
  promptDefinitionToPlayground,
  renderPromptMessages,
  renderPromptTemplate,
  type PromptDefinition
} from './promptTemplate';

describe('renderPromptTemplate', () => {
  it('substitutes variables in a single pass without recursive expansion', () => {
    const rendered = renderPromptTemplate('Hello {{first}} and {{second}}!', { first: '{{second}}', second: 'World' });
    expect(rendered).toBe('Hello {{second}} and World!');
  });

  it('trims whitespace around variable names inside braces', () => {
    expect(
      renderPromptTemplate('Ticket {{  ticket_id  }} for {{user_name}}', { ticket_id: '42', user_name: 'Ada' })
    ).toBe('Ticket 42 for Ada');
  });

  it('matches Go contract triple-brace and unclosed brace behavior', () => {
    expect(renderPromptTemplate('{{{name}}}', { name: 'OLP' })).toBe('{OLP}');
    expect(renderPromptTemplate('Unclosed {{name', { name: 'OLP' })).toBe('Unclosed {{name');
    expect(renderPromptTemplate('Unknown {{missing}} stays', { name: 'OLP' })).toBe('Unknown {{missing}} stays');
  });

  it('renders conditional sections, inverted sections, array loops, and preview partials', () => {
    const tpl =
      '{{#include_examples}}Examples: {{#items}}[{{.}}]{{/items}}{{/include_examples}}{{^include_examples}}No examples{{/include_examples}} {{> rubric@production}}';
    expect(
      renderPromptTemplate(
        tpl,
        { include_examples: true, items: ['a', 'b'] },
        { 'rubric@production': 'Follow {{tone}}', tone: 'ignored' }
      )
    ).toBe('Examples: [a][b] Follow {{tone}}');
    expect(
      renderPromptTemplate(
        tpl,
        { include_examples: false, items: [], tone: 'formal' },
        { 'rubric@production': 'Follow {{tone}}' }
      )
    ).toBe('No examples Follow formal');
  });
});

describe('renderPromptMessages', () => {
  it('renders message contents without mutating the input array', () => {
    const raw = [
      { role: 'user' as const, content: 'Summarize {{topic}}' },
      { role: 'assistant' as const, content: 'Sure, about {{topic}}.' }
    ];
    const rendered = renderPromptMessages(raw, { topic: 'HTTP/3' });
    expect(rendered).toEqual([
      { role: 'user', content: 'Summarize HTTP/3' },
      { role: 'assistant', content: 'Sure, about HTTP/3.' }
    ]);
    expect(raw[0]?.content).toBe('Summarize {{topic}}');
  });
});

describe('extractPromptVariables & collectPromptVariables', () => {
  it('extracts valid variable names matching ^[A-Za-z_][A-Za-z0-9_]{0,63}$ in order', () => {
    const vars = extractPromptVariables([
      'System for {{customer_tier}} and {{1invalid}} and {{bad-name}}',
      'User asks about {{ topic }} and {{{customer_tier}}} and {{_internal_2}}'
    ]);
    expect(vars).toEqual(['customer_tier', 'topic', '_internal_2']);
  });

  it('merges declared schema variables with detected placeholders and validates required ones', () => {
    const descriptors = collectPromptVariables(
      {
        type: 'object',
        properties: { customer: { type: 'string' }, locale: { type: 'string' } },
        required: ['customer'],
        additionalProperties: false
      },
      ['Hello {{customer}}, help with {{topic}}']
    );

    expect(descriptors).toEqual([
      { name: 'customer', required: true, declared: true, detected: true },
      { name: 'locale', required: false, declared: true, detected: false },
      { name: 'topic', required: false, declared: false, detected: true }
    ]);

    expect(findMissingRequiredVariables(descriptors, { customer: '   ', topic: 'billing' })).toEqual(['customer']);
    expect(findMissingRequiredVariables(descriptors, { customer: 'Acme' })).toEqual([]);
    expect(buildRenderValues(descriptors, { customer: 'Acme', topic: '' })).toEqual({ customer: 'Acme', locale: '' });
  });
});

describe('promptDefinitionToPlayground & playgroundToPromptDefinition', () => {
  it('maps a single-turn prompt with system instructions and defaults into Playground fields', () => {
    const def: PromptDefinition = {
      messages: [
        { role: 'system', content: 'You are {{persona}}.' },
        { role: 'user', content: 'Explain {{concept}}.' }
      ],
      variable_schema: {
        type: 'object',
        properties: { persona: { type: 'string' }, concept: { type: 'string' } },
        required: ['persona', 'concept'],
        additionalProperties: false
      },
      default_parameters: { temperature: 0.3, top_p: 0.9, max_output_tokens: 512 }
    };

    expect(promptDefinitionToPlayground(def)).toEqual({
      systemPrompt: 'You are {{persona}}.',
      messages: [],
      input: 'Explain {{concept}}.',
      temperature: '0.3',
      topP: '0.9',
      maxOutputTokens: '512'
    });
  });

  it('maps multi-turn prompts into Playground messages array', () => {
    const def: PromptDefinition = {
      messages: [
        { role: 'system', content: 'Be brief.' },
        { role: 'user', content: 'Example {{a}}' },
        { role: 'assistant', content: 'Result {{b}}' },
        { role: 'user', content: 'Now {{c}}' }
      ],
      variable_schema: { type: 'object', properties: {}, required: [], additionalProperties: false }
    };

    expect(promptDefinitionToPlayground(def)).toEqual({
      systemPrompt: 'Be brief.',
      messages: [
        { role: 'user', content: 'Example {{a}}' },
        { role: 'assistant', content: 'Result {{b}}' },
        { role: 'user', content: 'Now {{c}}' }
      ],
      input: '',
      temperature: '',
      topP: '',
      maxOutputTokens: ''
    });
  });

  it('builds a PromptDefinition from Playground state with detected variables and defaults', () => {
    const built = playgroundToPromptDefinition({
      systemPrompt: 'You are {{persona}}.',
      messages: [{ role: 'user', content: 'First {{item}}' }],
      input: 'Follow-up {{detail}}',
      temperature: '0.4',
      topP: '0.85',
      maxOutputTokens: '1024'
    });

    expect(built).toEqual({
      messages: [
        { role: 'system', content: 'You are {{persona}}.' },
        { role: 'user', content: 'First {{item}}' },
        { role: 'user', content: 'Follow-up {{detail}}' }
      ],
      variable_schema: {
        type: 'object',
        properties: { persona: { type: 'string' }, item: { type: 'string' }, detail: { type: 'string' } },
        required: ['persona', 'item', 'detail'],
        additionalProperties: false
      },
      default_parameters: { temperature: 0.4, top_p: 0.85, max_output_tokens: 1024 }
    });
  });
});
