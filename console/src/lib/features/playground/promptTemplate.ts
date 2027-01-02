import { normalizeDecimal } from '#lib/editing/validation.js';
import type { components } from '#lib/management/schema.js';
import type { PlaygroundMessage } from './api';

export type PromptDefinition = components['schemas']['PromptDefinition'];
export type PromptMessage = components['schemas']['PromptMessage'];
export type PromptVariableSchema = components['schemas']['PromptVariableSchema'];

export const PROMPT_VARIABLE_NAME_PATTERN = /^[A-Za-z_][A-Za-z0-9_]{0,63}$/;

export type PromptVariableDescriptor = { name: string; required: boolean; declared: boolean; detected: boolean };

export type PlaygroundPromptFields = {
  systemPrompt: string;
  messages: PlaygroundMessage[];
  input: string;
  temperature: string;
  topP: string;
  maxOutputTokens: string;
};

/**
 * Single-pass `{{name}}` substitution matching internal/domain/prompts/contract.go:L117-L166.
 * Variable values containing `{{other}}` are never re-scanned or expanded recursively.
 */
export function renderPromptTemplate(template: string, values: Readonly<Record<string, string>>): string {
  let out = '';
  for (let i = 0; i < template.length;) {
    const start = template.indexOf('{{', i);
    if (start < 0) {
      out += template.slice(i);
      break;
    }
    out += template.slice(i, start);
    if (start + 2 < template.length && template[start + 2] === '{') {
      out += '{';
      i = start + 1;
      continue;
    }
    const close = template.indexOf('}}', start + 2);
    if (close < 0) {
      out += template.slice(start);
      break;
    }
    const candidate = template.slice(start + 2, close).trim();
    if (Object.hasOwn(values, candidate)) {
      out += values[candidate] ?? '';
      i = close + 2;
      continue;
    }
    out += '{{';
    i = start + 2;
  }
  return out;
}

export function renderPromptMessages(
  messages: readonly PlaygroundMessage[],
  values: Readonly<Record<string, string>>
): PlaygroundMessage[] {
  return messages.map((message) => ({ ...message, content: renderPromptTemplate(message.content, values) }));
}

/**
 * Detects valid `{{name}}` placeholders across one or more texts using the same
 * brace-scanning rules as internal/domain/prompts/contract.go.
 */
export function extractPromptVariables(texts: readonly string[]): string[] {
  const seen = new Set<string>();
  const ordered: string[] = [];

  for (const text of texts) {
    for (let i = 0; i < text.length;) {
      const start = text.indexOf('{{', i);
      if (start < 0) break;
      if (start + 2 < text.length && text[start + 2] === '{') {
        i = start + 1;
        continue;
      }
      const close = text.indexOf('}}', start + 2);
      if (close < 0) break;
      const candidate = text.slice(start + 2, close).trim();
      if (PROMPT_VARIABLE_NAME_PATTERN.test(candidate)) {
        if (!seen.has(candidate)) {
          seen.add(candidate);
          ordered.push(candidate);
        }
        i = close + 2;
        continue;
      }
      i = start + 2;
    }
  }

  return ordered;
}

export function collectPromptVariables(
  schema: PromptVariableSchema | null | undefined,
  texts: readonly string[]
): PromptVariableDescriptor[] {
  const detectedList = extractPromptVariables(texts);
  const detectedSet = new Set(detectedList);
  const requiredSet = new Set(schema?.required ?? []);
  const declaredNames = Object.keys(schema?.properties ?? {});
  const seen = new Set<string>();
  const result: PromptVariableDescriptor[] = [];

  for (const name of declaredNames) {
    if (!PROMPT_VARIABLE_NAME_PATTERN.test(name) || seen.has(name)) continue;
    seen.add(name);
    result.push({ name, required: requiredSet.has(name), declared: true, detected: detectedSet.has(name) });
  }

  for (const name of detectedList) {
    if (seen.has(name)) continue;
    seen.add(name);
    result.push({ name, required: requiredSet.has(name), declared: false, detected: true });
  }

  return result;
}

export function findMissingRequiredVariables(
  variables: readonly PromptVariableDescriptor[],
  values: Readonly<Record<string, string>>
): string[] {
  return variables
    .filter((variable) => variable.required && (values[variable.name] ?? '').trim() === '')
    .map((variable) => variable.name);
}

export function buildRenderValues(
  variables: readonly PromptVariableDescriptor[],
  values: Readonly<Record<string, string>>
): Record<string, string> {
  const resolved: Record<string, string> = {};
  for (const variable of variables) {
    const value = values[variable.name];
    if (variable.declared) {
      resolved[variable.name] = value ?? '';
    } else if (value !== undefined && value !== '') {
      resolved[variable.name] = value;
    }
  }
  return resolved;
}

export function promptDefinitionToPlayground(definition: PromptDefinition): PlaygroundPromptFields {
  const systemParts: string[] = [];
  const conversation: PlaygroundMessage[] = [];

  for (const message of definition.messages ?? []) {
    if (message.role === 'system') {
      systemParts.push(message.content);
    } else {
      conversation.push({ role: message.role, content: message.content });
    }
  }

  const singleUserOnly = conversation.length === 1 && conversation[0]?.role === 'user';
  const messages = singleUserOnly ? [] : conversation;
  const input = singleUserOnly ? (conversation[0]?.content ?? '') : '';

  const defaults = definition.default_parameters;
  return {
    systemPrompt: systemParts.join('\n\n'),
    messages,
    input,
    temperature: defaults?.temperature !== undefined ? String(defaults.temperature) : '',
    topP: defaults?.top_p !== undefined ? String(defaults.top_p) : '',
    maxOutputTokens: defaults?.max_output_tokens !== undefined ? String(defaults.max_output_tokens) : ''
  };
}

export type BuildPromptDefinitionInput = {
  systemPrompt: string;
  messages: readonly PlaygroundMessage[];
  input: string;
  temperature: string;
  topP: string;
  maxOutputTokens: string;
  existingSchema?: PromptVariableSchema | null;
};

export function playgroundToPromptDefinition(source: BuildPromptDefinitionInput): PromptDefinition {
  const messages: PromptMessage[] = [];
  if (source.systemPrompt.trim() !== '') {
    messages.push({ role: 'system', content: source.systemPrompt });
  }
  for (const message of source.messages) {
    if (message.role === 'tool' || message.content.trim() === '') continue;
    messages.push({ role: message.role, content: message.content });
  }
  if (source.input.trim() !== '') {
    messages.push({ role: 'user', content: source.input });
  }

  const texts = messages.map((message) => message.content);
  const descriptors = collectPromptVariables(source.existingSchema, texts);
  const properties: Record<string, { type: 'string' }> = {};
  const required: string[] = [];

  for (const descriptor of descriptors) {
    properties[descriptor.name] = { type: 'string' };
    // A placeholder the schema has not declared yet is required; a declared one keeps its setting.
    if (descriptor.required || (descriptor.detected && !descriptor.declared)) {
      required.push(descriptor.name);
    }
  }

  const defaults: NonNullable<PromptDefinition['default_parameters']> = {};
  if (source.temperature.trim() !== '') {
    const temperature = Number(normalizeDecimal(source.temperature));
    if (Number.isFinite(temperature)) defaults.temperature = temperature;
  }
  if (source.topP.trim() !== '') {
    const topP = Number(normalizeDecimal(source.topP));
    if (Number.isFinite(topP)) defaults.top_p = topP;
  }
  if (source.maxOutputTokens.trim() !== '') {
    const maxOutputTokens = Number(source.maxOutputTokens.trim());
    if (Number.isInteger(maxOutputTokens)) defaults.max_output_tokens = maxOutputTokens;
  }

  return {
    messages,
    variable_schema: { type: 'object', properties, required, additionalProperties: false },
    ...(Object.keys(defaults).length > 0 ? { default_parameters: defaults } : {})
  };
}
