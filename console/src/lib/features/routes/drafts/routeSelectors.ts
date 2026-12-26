import { isJsonObject, parseJsonArray } from '#lib/editing/json.js';

export type SelectorTriState = '' | 'true' | 'false';

export type EditableAttributionEntry = { key: string; values: string; originalValues?: string[] };

export type EditableSelectorRow = {
  id: string;
  route: string;
  tags: string;
  minInputTokens: string;
  maxInputTokens: string;
  streaming: SelectorTriState;
  tools: SelectorTriState;
  structuredOutput: SelectorTriState;
  attribution: EditableAttributionEntry[];
  extraWhen: Record<string, unknown>;
  extraRoot: Record<string, unknown>;
};

const KNOWN_ROOT_KEYS = new Set(['id', 'when', 'route', 'tags']);
const KNOWN_WHEN_KEYS = new Set([
  'min_input_tokens',
  'max_input_tokens',
  'streaming',
  'tools',
  'structured_output',
  'attribution'
]);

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
    attribution: [],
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

function readAttributionEntries(value: unknown): EditableAttributionEntry[] | null {
  if (value === undefined || value === null) return [];
  if (!isJsonObject(value)) return null;
  const entries: EditableAttributionEntry[] = [];
  for (const [key, rawValues] of Object.entries(value)) {
    if (!Array.isArray(rawValues) || !rawValues.every((item): item is string => typeof item === 'string')) {
      return null;
    }
    // A comma or surrounding whitespace can be part of a literal JSON label.
    const entry: EditableAttributionEntry = { key, values: rawValues.join(', ') };
    if (rawValues.some((value) => value.includes(',') || value.trim() !== value)) entry.originalValues = rawValues;
    entries.push(entry);
  }
  return entries;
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
    const attribution = readAttributionEntries(when.attribution);
    const extraWhen: Record<string, unknown> = {};
    for (const [k, v] of Object.entries(when)) {
      if (!KNOWN_WHEN_KEYS.has(k)) extraWhen[k] = v;
    }
    if (attribution === null && 'attribution' in when) {
      extraWhen.attribution = when.attribution;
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
      attribution: attribution ?? [],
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

    const attribution: Record<string, string[]> = Object.create(null);
    for (const entry of row.attribution) {
      const key = entry.key.trim();
      if (key && entry.originalValues && entry.values === entry.originalValues.join(', ')) {
        attribution[key] = entry.originalValues;
        continue;
      }
      const values = entry.values
        .split(',')
        .map((item) => item.trim())
        .filter(Boolean);
      if (key && values.length > 0) {
        attribution[key] = values;
      }
    }
    if (Object.keys(attribution).length > 0) {
      when.attribution = attribution;
    }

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
