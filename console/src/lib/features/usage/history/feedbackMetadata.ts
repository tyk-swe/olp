import { parseJsonObject } from '#lib/editing/json.js';

export const FEEDBACK_METADATA_MAX_BYTES = 8192;

export type FeedbackMetadataTag = { key: string; value: string };

export type SplitFeedbackMetadata = { comment: string; tags: FeedbackMetadataTag[]; tagsJson: string };

function formatTagValue(value: unknown): string {
  if (typeof value === 'string') return value;
  if (typeof value === 'number' || typeof value === 'boolean') return String(value);
  try {
    return JSON.stringify(value);
  } catch {
    return String(value);
  }
}

export function splitFeedbackMetadata(metadata: Record<string, unknown> | null | undefined): SplitFeedbackMetadata {
  if (!metadata || typeof metadata !== 'object' || Array.isArray(metadata)) {
    return { comment: '', tags: [], tagsJson: '' };
  }
  const hasStringText = typeof metadata.text === 'string';
  const comment = hasStringText ? (metadata.text as string).trim() : '';
  const tagObject: Record<string, unknown> = {};
  const tags: FeedbackMetadataTag[] = [];
  for (const [key, value] of Object.entries(metadata)) {
    if (key === 'text' && hasStringText) continue;
    tagObject[key] = value;
    tags.push({ key, value: formatTagValue(value) });
  }
  const tagsJson = Object.keys(tagObject).length > 0 ? JSON.stringify(tagObject, null, 2) : '';
  return { comment, tags, tagsJson };
}

export type BuildFeedbackMetadataResult =
  { ok: true; metadata: Record<string, unknown> | undefined } | { ok: false; error: string };

export function buildFeedbackMetadata(
  comment: string,
  tagsJson: string,
  options?: { omitEmpty?: boolean }
): BuildFeedbackMetadataResult {
  const merged: Record<string, unknown> = {};
  const trimmedTags = tagsJson.trim();
  if (trimmedTags) {
    const parsed = parseJsonObject(trimmedTags);
    if (!parsed) {
      return { ok: false, error: 'Tags must be a valid JSON object.' };
    }
    // A non-string `text` stored through the API is not the comment and is kept.
    if (typeof parsed.text === 'string') {
      return { ok: false, error: 'The tag name “text” is reserved for the comment. Rename the tag.' };
    }
    for (const [key, value] of Object.entries(parsed)) {
      merged[key] = value;
    }
  }

  const trimmedComment = comment.trim();
  if (trimmedComment) {
    merged.text = trimmedComment;
  }

  const encodedBytes = new TextEncoder().encode(JSON.stringify(merged)).length;
  if (encodedBytes > FEEDBACK_METADATA_MAX_BYTES) {
    return { ok: false, error: `Feedback notes and tags must be at most ${FEEDBACK_METADATA_MAX_BYTES} bytes.` };
  }

  if (Object.keys(merged).length === 0 && options?.omitEmpty) {
    return { ok: true, metadata: undefined };
  }

  return { ok: true, metadata: merged };
}
