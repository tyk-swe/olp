import type { RequestPayload } from '#lib/features/usage/history/api.js';
import type { PlaygroundMessage } from './api';

export type ReplayHydrationFields = {
  systemPrompt: string;
  messages: PlaygroundMessage[];
  input: string;
  rawJson: string | null;
  temperature?: string;
  topP?: string;
  maxOutputTokens?: string;
};

function extractText(value: unknown): string {
  if (typeof value === 'string') return value;
  if (Array.isArray(value)) {
    return value
      .map((part) => {
        if (typeof part === 'string') return part;
        if (part && typeof part === 'object' && 'text' in part && typeof part.text === 'string') {
          return part.text;
        }
        return '';
      })
      .filter(Boolean)
      .join('\n');
  }
  return '';
}

function numericField(record: Record<string, unknown>, ...keys: string[]): string | undefined {
  for (const key of keys) {
    const val = record[key];
    if (typeof val === 'number' && Number.isFinite(val)) {
      return String(val);
    }
  }
  return undefined;
}

/**
 * Extracts Playground composer fields from a locally retained redacted payload.
 * Keeps prior conversation turns in `messages` and places a trailing user turn
 * into `input` so the operator can edit and run immediately.
 */
export function extractReplayFields(payload: RequestPayload): ReplayHydrationFields {
  const inputObj =
    payload.input && typeof payload.input === 'object' && !Array.isArray(payload.input)
      ? (payload.input as Record<string, unknown>)
      : null;

  const rawJson = inputObj ? JSON.stringify(inputObj, null, 2) : null;
  if (!inputObj) {
    return { systemPrompt: '', messages: [], input: '', rawJson };
  }

  const systemParts: string[] = [];
  for (const sysKey of ['system', 'instructions', 'preamble'] as const) {
    if (sysKey in inputObj && inputObj[sysKey] != null) {
      const text = extractText(inputObj[sysKey]).trim();
      if (text) systemParts.push(text);
    }
  }

  const parsedMessages: PlaygroundMessage[] = [];
  if (Array.isArray(inputObj.messages)) {
    for (const item of inputObj.messages) {
      if (!item || typeof item !== 'object') continue;
      const rec = item as Record<string, unknown>;
      const roleRaw = typeof rec.role === 'string' ? rec.role.trim().toLowerCase() : '';
      const text = extractText(rec.content);
      if (roleRaw === 'system' || roleRaw === 'developer') {
        if (text.trim()) systemParts.push(text.trim());
        continue;
      }
      if (roleRaw === 'user' || roleRaw === 'assistant') {
        parsedMessages.push({ role: roleRaw, content: text });
      }
    }
  } else if ('input' in inputObj && inputObj.input != null) {
    if (typeof inputObj.input === 'string') {
      parsedMessages.push({ role: 'user', content: inputObj.input });
    } else if (Array.isArray(inputObj.input)) {
      for (const item of inputObj.input) {
        if (typeof item === 'string') {
          parsedMessages.push({ role: 'user', content: item });
        } else if (item && typeof item === 'object') {
          const rec = item as Record<string, unknown>;
          const roleRaw = typeof rec.role === 'string' ? rec.role.trim().toLowerCase() : 'user';
          const text = extractText(rec.content);
          if (roleRaw === 'system' || roleRaw === 'developer') {
            if (text.trim()) systemParts.push(text.trim());
          } else if (roleRaw === 'user' || roleRaw === 'assistant') {
            parsedMessages.push({ role: roleRaw, content: text });
          }
        }
      }
    }
  } else if (typeof inputObj.prompt === 'string' && inputObj.prompt) {
    parsedMessages.push({ role: 'user', content: inputObj.prompt });
  }

  let input = '';
  let messages = parsedMessages;
  if (parsedMessages.length > 0 && parsedMessages.at(-1)?.role === 'user') {
    input = parsedMessages.at(-1)!.content;
    messages = parsedMessages.slice(0, -1);
  }

  return {
    systemPrompt: systemParts.join('\n\n'),
    messages,
    input,
    rawJson,
    temperature: numericField(inputObj, 'temperature'),
    topP: numericField(inputObj, 'top_p'),
    maxOutputTokens: numericField(inputObj, 'max_tokens', 'max_output_tokens', 'max_completion_tokens')
  };
}
