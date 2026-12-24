import { isJsonObject, parseJsonArray } from '#lib/editing/json.js';

export type SelectorTriState = '' | 'true' | 'false';

export type EditableSelectorRow = {
  id: string;
  route: string;
  tags: string;
  minInputTokens: string;
  maxInputTokens: string;
  streaming: SelectorTriState;
  tools: SelectorTriState;
  structuredOutput: SelectorTriState;
  extraWhen: Record<string, unknown>;
  extraRoot: Record<string, unknown>;
};

const KNOWN_ROOT_KEYS = new Set(['id', 'when', 'route', 'tags']);
const KNOWN_WHEN_KEYS = new Set(['min_input_tokens', 'max_input_tokens', 'streaming', 'tools', 'structured_output']);

export const ROUTE_SELECTORS_TEMPLATE = JSON.stringify(
  [{ id: 'short', when: { max_input_tokens: 2000 }, tags: ['small'] }],
  null,
  2
);

export function emptySelectorRow(index: number): EditableSelectorRow {
  return {
    id: `selector_${index + 1}`,
    route: '',
    tags: '',
    minInputTokens: '',
    maxInputTokens: '',
    streaming: '',
    tools: '',
    structuredOutput: '',
    extraWhen: {},
    extraRoot: {}
  };
}

function toTriState(value: unknown): SelectorTriState {
  if (value === true) return 'true';
  if (value === false) return 'false';
  return '';
}

function fromTriState(value: SelectorTriState): boolean | undefined {
  if (value === 'true') return true;
  if (value === 'false') return false;
  return undefined;
}

export function readSelectorRows(jsonText: string): EditableSelectorRow[] | null {
  if (!jsonText.trim()) return [];
  const arr = parseJsonArray(jsonText);
  if (!arr) return null;
  const rows: EditableSelectorRow[] = [];
  for (const item of arr) {
    if (!isJsonObject(item)) return null;
    const when = isJsonObject(item.when) ? item.when : {};
    const extraRoot: Record<string, unknown> = {};
    for (const [k, v] of Object.entries(item)) {
      if (!KNOWN_ROOT_KEYS.has(k)) extraRoot[k] = v;
    }
    const extraWhen: Record<string, unknown> = {};
    for (const [k, v] of Object.entries(when)) {
      if (!KNOWN_WHEN_KEYS.has(k)) extraWhen[k] = v;
    }
    rows.push({
      id: typeof item.id === 'string' ? item.id : '',
      route: typeof item.route === 'string' ? item.route : '',
      tags: Array.isArray(item.tags) ? item.tags.filter((t): t is string => typeof t === 'string').join(', ') : '',
      minInputTokens: typeof when.min_input_tokens === 'number' ? String(when.min_input_tokens) : '',
      maxInputTokens: typeof when.max_input_tokens === 'number' ? String(when.max_input_tokens) : '',
      streaming: toTriState(when.streaming),
      tools: toTriState(when.tools),
      structuredOutput: toTriState(when.structured_output),
      extraWhen,
      extraRoot
    });
  }
  return rows;
}

export function serializeSelectorRows(rows: EditableSelectorRow[]): string {
  const entries = rows.map((row) => {
    const when: Record<string, unknown> = { ...row.extraWhen };
    const minTokens = Number(row.minInputTokens.trim());
    if (row.minInputTokens.trim() && Number.isSafeInteger(minTokens)) when.min_input_tokens = minTokens;
    const maxTokens = Number(row.maxInputTokens.trim());
    if (row.maxInputTokens.trim() && Number.isSafeInteger(maxTokens)) when.max_input_tokens = maxTokens;
    const streaming = fromTriState(row.streaming);
    if (streaming !== undefined) when.streaming = streaming;
    const tools = fromTriState(row.tools);
    if (tools !== undefined) when.tools = tools;
    const structured = fromTriState(row.structuredOutput);
    if (structured !== undefined) when.structured_output = structured;

    const tags = row.tags
      .split(',')
      .map((item) => item.trim())
      .filter(Boolean);

    return {
      ...row.extraRoot,
      id: row.id.trim(),
      when,
      ...(row.route.trim() ? { route: row.route.trim() } : {}),
      ...(tags.length ? { tags } : {})
    };
  });
  return JSON.stringify(entries, null, 2);
}
