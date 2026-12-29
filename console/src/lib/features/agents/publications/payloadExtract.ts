import type { RequestPayload } from '#lib/features/usage/history/api.js';

function renderContent(value: unknown): string {
  if (typeof value === 'string') return value;
  if (Array.isArray(value)) {
    const parts = value
      .map((part) => {
        if (typeof part === 'string') return part;
        if (part && typeof part === 'object' && 'text' in part && typeof part.text === 'string') return part.text;
        return JSON.stringify(part);
      })
      .filter(Boolean);
    return parts.join('\n');
  }
  if (value == null) return '';
  return JSON.stringify(value);
}

function extractFromMessageList(messages: unknown[]): string {
  for (let i = messages.length - 1; i >= 0; i--) {
    const item = messages[i];
    if (item && typeof item === 'object') {
      const record = item as Record<string, unknown>;
      if (typeof record.role === 'string' && record.role.toLowerCase() === 'user') {
        const text = renderContent(record.content);
        if (text) return text;
      }
    }
  }
  for (let i = messages.length - 1; i >= 0; i--) {
    const item = messages[i];
    if (item && typeof item === 'object') {
      const record = item as Record<string, unknown>;
      if (typeof record.role !== 'string' || record.role.toLowerCase() !== 'assistant') {
        const text = renderContent(record.content);
        if (text) return text;
      }
    }
  }
  return '';
}

export function extractDatasetCaseFromPayload(payload: RequestPayload): { input: string; expectedOutput: string } {
  let inputText = '';
  const rawInput = payload.input;

  if (typeof rawInput === 'string') {
    inputText = rawInput;
  } else if (rawInput && typeof rawInput === 'object' && !Array.isArray(rawInput)) {
    const doc = rawInput as Record<string, unknown>;
    if (Array.isArray(doc.messages)) {
      inputText = extractFromMessageList(doc.messages);
    } else if (typeof doc.input === 'string') {
      inputText = doc.input;
    } else if (Array.isArray(doc.input)) {
      inputText = extractFromMessageList(doc.input);
    } else if (typeof doc.prompt === 'string') {
      inputText = doc.prompt;
    }
    if (!inputText) {
      inputText = JSON.stringify(rawInput);
    }
  } else if (rawInput != null) {
    inputText = JSON.stringify(rawInput);
  }

  return { input: inputText, expectedOutput: payload.output ?? '' };
}
