import { isJsonObject, parseJson } from '#lib/editing/json.js';

/**
 * Extracts assistant text deltas from a raw provider SSE frame across
 * OpenAI Chat Completions, OpenAI Responses, Anthropic Messages, and Gemini.
 */
export function extractStreamText(frame: string): string {
  const chunks: string[] = [];
  const lines = frame.split(/\r?\n/);
  let sawDataLine = false;

  for (const line of lines) {
    if (!line.startsWith('data:')) continue;
    sawDataLine = true;
    const payload = line.slice(5).trim();
    if (!payload || payload === '[DONE]') continue;
    const text = extractFromJsonPayload(payload);
    if (text) chunks.push(text);
  }

  if (!sawDataLine) {
    const trimmed = frame.trim();
    if (trimmed && trimmed !== '[DONE]') {
      const text = extractFromJsonPayload(trimmed);
      if (text) chunks.push(text);
    }
  }

  return chunks.join('');
}

function extractFromJsonPayload(raw: string): string {
  const parsed = parseJson(raw);
  if (!parsed.ok || !isJsonObject(parsed.value)) return '';
  const obj = parsed.value;

  // OpenAI Chat Completions: choices[0].delta.content (string or content parts)
  if (Array.isArray(obj.choices)) {
    const parts: string[] = [];
    for (const choice of obj.choices) {
      if (!isJsonObject(choice)) continue;
      const delta = isJsonObject(choice.delta) ? choice.delta : isJsonObject(choice.message) ? choice.message : null;
      if (!delta) continue;
      if (typeof delta.content === 'string') {
        parts.push(delta.content);
      } else if (Array.isArray(delta.content)) {
        for (const item of delta.content) {
          if (isJsonObject(item) && typeof item.text === 'string') parts.push(item.text);
        }
      }
    }
    if (parts.length > 0) return parts.join('');
  }

  // OpenAI Responses API: response.output_text.delta
  if (obj.type === 'response.output_text.delta' && typeof obj.delta === 'string') {
    return obj.delta;
  }

  // Anthropic Messages API: content_block_delta with delta.type === 'text_delta'
  if (obj.type === 'content_block_delta' && isJsonObject(obj.delta) && typeof obj.delta.text === 'string') {
    return obj.delta.text;
  }

  // Gemini generateContent / streamGenerateContent: candidates[].content.parts[].text
  if (Array.isArray(obj.candidates)) {
    const parts: string[] = [];
    for (const candidate of obj.candidates) {
      if (!isJsonObject(candidate) || !isJsonObject(candidate.content)) continue;
      if (!Array.isArray(candidate.content.parts)) continue;
      for (const part of candidate.content.parts) {
        if (isJsonObject(part) && typeof part.text === 'string') {
          parts.push(part.text);
        }
      }
    }
    if (parts.length > 0) return parts.join('');
  }

  return '';
}
