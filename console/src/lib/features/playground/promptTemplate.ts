import { normalizeDecimal } from '#lib/editing/validation.js';
import type { components } from '#lib/management/schema.js';
import type { PlaygroundMessage } from './api';

export type PromptDefinition = components['schemas']['PromptDefinition'];
export type PromptMessage = components['schemas']['PromptMessage'];
export type PromptVariableProperty = components['schemas']['PromptVariableProperty'];
export type PromptVariableSchema = components['schemas']['PromptVariableSchema'];
export type PromptVariableType = PromptVariableProperty['type'];

export const PROMPT_VARIABLE_NAME_PATTERN = /^[A-Za-z_][A-Za-z0-9_]{0,63}$/;
const MAX_PARTIAL_DEPTH = 3;
const MAX_ARRAY_ITEMS = 64;

export type PromptVariableDescriptor = {
  name: string;
  required: boolean;
  declared: boolean;
  detected: boolean;
  type?: PromptVariableType;
  enum?: readonly string[];
  defaultValue?: string;
  description?: string;
};

export type PlaygroundPromptFields = {
  systemPrompt: string;
  messages: PlaygroundMessage[];
  input: string;
  temperature: string;
  topP: string;
  maxOutputTokens: string;
};

export type TemplateValue = string | number | boolean | readonly string[];

type TemplateNode =
  | { kind: 'text'; text: string }
  | { kind: 'var'; name: string; raw: string }
  | { kind: 'section'; name: string; children: TemplateNode[] }
  | { kind: 'inverted'; name: string; children: TemplateNode[] }
  | { kind: 'partial'; ref: string; raw: string };

function parseTemplate(template: string): TemplateNode[] {
  const root: TemplateNode[] = [];
  const stack: { kind: 'section' | 'inverted'; name: string; children: TemplateNode[] }[] = [];

  const append = (node: TemplateNode) => {
    const top = stack.at(-1);
    if (top) {
      top.children.push(node);
    } else {
      root.push(node);
    }
  };

  for (let i = 0; i < template.length;) {
    const start = template.indexOf('{{', i);
    if (start < 0) {
      append({ kind: 'text', text: template.slice(i) });
      break;
    }
    if (start > i) {
      append({ kind: 'text', text: template.slice(i, start) });
    }
    if (start + 2 < template.length && template[start + 2] === '{') {
      append({ kind: 'text', text: '{' });
      i = start + 1;
      continue;
    }
    const close = template.indexOf('}}', start + 2);
    if (close < 0) {
      append({ kind: 'text', text: template.slice(start) });
      break;
    }
    const raw = template.slice(start, close + 2);
    const inner = template.slice(start + 2, close).trim();

    if (inner.startsWith('>')) {
      const ref = inner.slice(1).trim();
      append({ kind: 'partial', ref, raw });
      i = close + 2;
      continue;
    }
    if (inner.startsWith('#') || inner.startsWith('^')) {
      const name = inner.slice(1).trim();
      if (PROMPT_VARIABLE_NAME_PATTERN.test(name)) {
        stack.push({ kind: inner[0] === '#' ? 'section' : 'inverted', name, children: [] });
        i = close + 2;
        continue;
      }
    }
    if (inner.startsWith('/')) {
      const name = inner.slice(1).trim();
      const top = stack.at(-1);
      if (top && top.name === name) {
        stack.pop();
        append({ kind: top.kind, name: top.name, children: top.children });
        i = close + 2;
        continue;
      }
    }
    if (inner === '.' || PROMPT_VARIABLE_NAME_PATTERN.test(inner)) {
      append({ kind: 'var', name: inner, raw });
      i = close + 2;
      continue;
    }
    append({ kind: 'text', text: '{{' });
    i = start + 2;
  }

  // Flush any unclosed sections as literal text so client-side preview never crashes mid-edit.
  while (stack.length > 0) {
    const top = stack.pop()!;
    const sigil = top.kind === 'section' ? '#' : '^';
    append({ kind: 'text', text: `{{${sigil}${top.name}}}` });
    for (const child of top.children) append(child);
  }

  return root;
}

function isTruthy(value: TemplateValue | undefined): boolean {
  if (value === undefined) return false;
  if (typeof value === 'boolean') return value;
  if (typeof value === 'number') return value !== 0 && !Number.isNaN(value);
  if (typeof value === 'string') return value !== '' && value !== 'false';
  if (Array.isArray(value)) return value.length > 0;
  return false;
}

function formatValue(value: TemplateValue): string {
  if (Array.isArray(value)) return value.join(', ');
  return String(value);
}

function renderNodes(
  nodes: readonly TemplateNode[],
  values: Readonly<Record<string, TemplateValue>>,
  partials: Readonly<Record<string, string>> | undefined,
  loopItem: string | undefined,
  depth: number,
  activePartials: Set<string>
): string {
  let out = '';
  for (const node of nodes) {
    switch (node.kind) {
      case 'text':
        out += node.text;
        break;
      case 'var':
        if (node.name === '.') {
          out += loopItem ?? '';
        } else if (Object.hasOwn(values, node.name)) {
          out += formatValue(values[node.name] ?? '');
        } else {
          out += node.raw;
        }
        break;
      case 'section': {
        if (!Object.hasOwn(values, node.name)) break;
        const val = values[node.name];
        if (!isTruthy(val)) break;
        if (Array.isArray(val)) {
          for (const item of val.slice(0, MAX_ARRAY_ITEMS)) {
            out += renderNodes(node.children, values, partials, String(item), depth, activePartials);
          }
        } else {
          out += renderNodes(node.children, values, partials, loopItem, depth, activePartials);
        }
        break;
      }
      case 'inverted': {
        const val = Object.hasOwn(values, node.name) ? values[node.name] : undefined;
        if (!isTruthy(val)) {
          out += renderNodes(node.children, values, partials, loopItem, depth, activePartials);
        }
        break;
      }
      case 'partial': {
        if (
          partials &&
          Object.hasOwn(partials, node.ref) &&
          depth < MAX_PARTIAL_DEPTH &&
          !activePartials.has(node.ref)
        ) {
          activePartials.add(node.ref);
          const childNodes = parseTemplate(partials[node.ref] ?? '');
          out += renderNodes(childNodes, values, partials, undefined, depth + 1, activePartials);
          activePartials.delete(node.ref);
        } else {
          out += node.raw;
        }
        break;
      }
    }
  }
  return out;
}

/**
 * Single-pass bounded Mustache renderer matching internal/domain/prompts/template.go.
 * Supports `{{name}}`, `{{#flag}}...{{/flag}}`, `{{^flag}}...{{/flag}}`,
 * bounded string-array loops (`{{.}}`), and optional partial preview expansion.
 * Variable values containing `{{other}}` are never re-scanned or expanded recursively.
 */
export function renderPromptTemplate(
  template: string,
  values: Readonly<Record<string, TemplateValue>>,
  partials?: Readonly<Record<string, string>>
): string {
  const nodes = parseTemplate(template);
  return renderNodes(nodes, values, partials, undefined, 0, new Set());
}

export function renderPromptMessages(
  messages: readonly PlaygroundMessage[],
  values: Readonly<Record<string, TemplateValue>>,
  partials?: Readonly<Record<string, string>>
): PlaygroundMessage[] {
  return messages.map((message) => ({ ...message, content: renderPromptTemplate(message.content, values, partials) }));
}

/**
 * Detects valid `{{name}}`, `{{#name}}`, and `{{^name}}` variable names across one
 * or more texts using the same brace-scanning rules as internal/domain/prompts.
 */
export function extractPromptVariables(texts: readonly string[]): string[] {
  const seen = new Set<string>();
  const ordered: string[] = [];

  const record = (name: string) => {
    if (PROMPT_VARIABLE_NAME_PATTERN.test(name) && !seen.has(name)) {
      seen.add(name);
      ordered.push(name);
    }
  };

  const walk = (nodes: readonly TemplateNode[]) => {
    for (const node of nodes) {
      if (node.kind === 'var' && node.name !== '.') {
        record(node.name);
      } else if (node.kind === 'section' || node.kind === 'inverted') {
        record(node.name);
        walk(node.children);
      }
    }
  };

  for (const text of texts) {
    walk(parseTemplate(text));
  }

  return ordered;
}

function formatSchemaDefault(value: unknown, type: PromptVariableType | undefined): string | undefined {
  if (value === undefined) return undefined;
  if (type === 'array' && Array.isArray(value)) return value.map((item) => String(item)).join(', ');
  if (typeof value === 'string') return value;
  if (typeof value === 'number' || typeof value === 'boolean') return String(value);
  return JSON.stringify(value);
}

export function collectPromptVariables(
  schema: PromptVariableSchema | null | undefined,
  texts: readonly string[]
): PromptVariableDescriptor[] {
  const detectedList = extractPromptVariables(texts);
  const detectedSet = new Set(detectedList);
  const requiredSet = new Set(schema?.required ?? []);
  const properties = schema?.properties ?? {};
  const declaredNames = Object.keys(properties);
  const seen = new Set<string>();
  const result: PromptVariableDescriptor[] = [];

  for (const name of declaredNames) {
    if (!PROMPT_VARIABLE_NAME_PATTERN.test(name) || seen.has(name)) continue;
    seen.add(name);
    const prop = properties[name];
    const defaultValue = formatSchemaDefault(prop?.default, prop?.type);
    result.push({
      name,
      required: requiredSet.has(name),
      declared: true,
      detected: detectedSet.has(name),
      ...(prop?.type && prop.type !== 'string' ? { type: prop.type } : {}),
      ...(prop?.enum?.length ? { enum: prop.enum } : {}),
      ...(defaultValue !== undefined ? { defaultValue } : {}),
      ...(prop?.description ? { description: prop.description } : {})
    });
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

function coerceTypedRenderValue(variable: PromptVariableDescriptor, raw: string): TemplateValue {
  switch (variable.type) {
    case 'boolean': {
      const lowered = raw.trim().toLowerCase();
      if (lowered === 'true') return true;
      if (lowered === 'false') return false;
      return raw;
    }
    case 'integer':
    case 'number': {
      const parsed = Number(raw.trim());
      return Number.isFinite(parsed) && raw.trim() !== '' ? parsed : raw;
    }
    case 'array': {
      const trimmed = raw.trim();
      if (trimmed === '') return [];
      if (trimmed.startsWith('[')) {
        try {
          const parsed: unknown = JSON.parse(trimmed);
          if (Array.isArray(parsed)) return parsed.map((item) => String(item));
        } catch {
          // Fall back to comma-separated list.
        }
      }
      return trimmed
        .split(/[,\n]+/)
        .map((item) => item.trim())
        .filter(Boolean);
    }
    default:
      return raw;
  }
}

export function buildRenderValues(
  variables: readonly PromptVariableDescriptor[],
  values: Readonly<Record<string, string>>
): Record<string, TemplateValue> {
  const resolved: Record<string, TemplateValue> = {};
  for (const variable of variables) {
    const value = values[variable.name];
    if (value !== undefined && value !== '') {
      resolved[variable.name] = coerceTypedRenderValue(variable, value);
    } else if (variable.defaultValue !== undefined) {
      resolved[variable.name] = coerceTypedRenderValue(variable, variable.defaultValue);
    } else if (variable.declared) {
      resolved[variable.name] = variable.type === 'array' ? [] : '';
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
  const existingProps = source.existingSchema?.properties ?? {};
  const properties: Record<string, PromptVariableProperty> = {};
  const required: string[] = [];

  for (const descriptor of descriptors) {
    const existing = existingProps[descriptor.name];
    properties[descriptor.name] = existing ? { ...existing } : { type: 'string' };
    if (descriptor.required || (!descriptor.declared && descriptor.detected)) {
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
