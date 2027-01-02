import type { ActiveRoute } from '#lib/domain/routes/api.js';
import type { PlaygroundImageAttachment, PlaygroundMessage } from './api';
import { fail, type Outcome } from './publicGateway';

export const MAX_IMAGE_ATTACHMENTS_PER_MESSAGE = 5;
export const MAX_PLAYGROUND_PAYLOAD_BYTES = 10 * 1024 * 1024;
export const ALLOWED_IMAGE_MIME_TYPES = ['image/jpeg', 'image/png', 'image/gif', 'image/webp'] as const;
export type AllowedImageMimeType = (typeof ALLOWED_IMAGE_MIME_TYPES)[number];
export const IMAGE_FILE_ACCEPT = 'image/jpeg,image/png,image/gif,image/webp,.jpg,.jpeg,.png,.gif,.webp';
export const EXPORT_BASE64_PLACEHOLDER = '<BASE64_IMAGE_DATA>';

const allowedMimeList: readonly string[] = ALLOWED_IMAGE_MIME_TYPES;

export function isAllowedImageMime(mime: string): mime is AllowedImageMimeType {
  return allowedMimeList.includes(mime.trim().toLowerCase());
}

export function isDataImageUrl(url: string): boolean {
  return url.trim().toLowerCase().startsWith('data:');
}

export function parseDataImageUrl(url: string): { mimeType: string; data: string } | null {
  const trimmed = url.trim();
  if (!trimmed.toLowerCase().startsWith('data:')) return null;
  const comma = trimmed.indexOf(',');
  if (comma < 0) return null;
  const header = trimmed.slice(5, comma);
  const data = trimmed.slice(comma + 1);
  if (!data) return null;
  const parts = header.split(';').map((part) => part.trim());
  const mimeType = (parts[0] ?? '').toLowerCase();
  const isBase64 = parts.slice(1).some((part) => part.toLowerCase() === 'base64');
  if (!mimeType || !isBase64) return null;
  return { mimeType, data };
}

// The gateway's URL parser refuses a `%` that does not start an escape, except
// in the query.
const MALFORMED_ESCAPE = /%(?![\da-f]{2})/i;

// An escape need not be UTF-8 (`caf%E9`). Such a name stays as written.
function decodePathSegment(segment: string): string {
  try {
    return decodeURIComponent(segment);
  } catch {
    return segment;
  }
}

export function validateImageUrl(raw: string): Outcome<PlaygroundImageAttachment> {
  const trimmed = raw.trim();
  if (!trimmed) return fail('Enter an image URL.');
  let parsed: URL;
  try {
    parsed = new URL(trimmed);
  } catch {
    return fail('Enter a valid https:// image URL.');
  }
  if (parsed.protocol !== 'https:' || !parsed.hostname) {
    return fail('Image URLs must use https://.');
  }
  if ([parsed.username, parsed.password, parsed.pathname, parsed.hash].some((part) => MALFORMED_ESCAPE.test(part))) {
    return fail('Enter a valid https:// image URL.');
  }
  const pathSegment = parsed.pathname.split('/').filter(Boolean).at(-1);
  return {
    ok: true,
    value: { url: parsed.toString(), ...(pathSegment ? { filename: decodePathSegment(pathSegment) } : {}) }
  };
}

export function validateImageAttachment(attachment: PlaygroundImageAttachment): Outcome<void> {
  const url = attachment.url.trim();
  if (!url) return fail('Image attachment URL is required.');
  if (isDataImageUrl(url)) {
    const parsed = parseDataImageUrl(url);
    if (!parsed) return fail('Inline image must be a valid base64 data URL.');
    if (!isAllowedImageMime(parsed.mimeType)) {
      return fail(`Unsupported image type (${parsed.mimeType}). Upload a PNG, JPEG, GIF, or WebP image.`);
    }
    return { ok: true, value: undefined };
  }
  const checked = validateImageUrl(url);
  if (!checked.ok) return checked;
  if (attachment.mime_type && !isAllowedImageMime(attachment.mime_type)) {
    return fail(`Unsupported image type (${attachment.mime_type}). Upload a PNG, JPEG, GIF, or WebP image.`);
  }
  return { ok: true, value: undefined };
}

function bytesToBase64(bytes: Uint8Array): string {
  const chunkSize = 0x8000;
  let binary = '';
  for (let i = 0; i < bytes.length; i += chunkSize) {
    binary += String.fromCharCode(...bytes.subarray(i, i + chunkSize));
  }
  return btoa(binary);
}

export async function readImageFile(file: File): Promise<Outcome<PlaygroundImageAttachment>> {
  const mime = (file.type || '').trim().toLowerCase();
  if (!isAllowedImageMime(mime)) {
    const label = mime || file.name || 'unknown';
    return fail(`Unsupported image type (${label}). Upload a PNG, JPEG, GIF, or WebP image.`);
  }
  if (file.size >= MAX_PLAYGROUND_PAYLOAD_BYTES) {
    return fail(`"${file.name}" exceeds the 10 MiB playground request size limit.`);
  }
  try {
    const buffer = await file.arrayBuffer();
    const base64 = bytesToBase64(new Uint8Array(buffer));
    return {
      ok: true,
      value: { url: `data:${mime};base64,${base64}`, mime_type: mime, ...(file.name ? { filename: file.name } : {}) }
    };
  } catch {
    return fail(`Could not read "${file.name}".`);
  }
}

export function estimateJsonBytes(value: unknown): number {
  return new TextEncoder().encode(JSON.stringify(value)).byteLength;
}

export function validateAttachmentList(
  attachments: readonly PlaygroundImageAttachment[],
  maxPerMessage = MAX_IMAGE_ATTACHMENTS_PER_MESSAGE
): Outcome<void> {
  if (attachments.length > maxPerMessage) {
    return fail(`At most ${maxPerMessage} images are allowed per message.`);
  }
  for (const att of attachments) {
    const checked = validateImageAttachment(att);
    if (!checked.ok) return checked;
  }
  return { ok: true, value: undefined };
}

export function validateMultimodalPayloadBudget(
  messages: readonly PlaygroundMessage[],
  input: string,
  inputAttachments: readonly PlaygroundImageAttachment[]
): Outcome<void> {
  const inputCheck = validateAttachmentList(inputAttachments);
  if (!inputCheck.ok) return inputCheck;
  for (const msg of messages) {
    if (msg.attachments?.length) {
      if (msg.role !== 'user') {
        return fail('Image attachments are supported on user turns only.');
      }
      const msgCheck = validateAttachmentList(msg.attachments);
      if (!msgCheck.ok) return msgCheck;
    }
  }
  const bytes = estimateJsonBytes({ input, attachments: inputAttachments, messages });
  if (bytes >= MAX_PLAYGROUND_PAYLOAD_BYTES) {
    return fail('Total request size with attached images must stay under 10 MiB.');
  }
  return { ok: true, value: undefined };
}

export function hasExternalImageUrls(
  messages: readonly PlaygroundMessage[],
  inputAttachments: readonly PlaygroundImageAttachment[]
): boolean {
  if (inputAttachments.some((att) => !isDataImageUrl(att.url))) return true;
  return messages.some((msg) => (msg.attachments ?? []).some((att) => !isDataImageUrl(att.url)));
}

const bedrockModelPattern = /^(?:us\.|eu\.|apac\.|global\.)?(?:amazon|anthropic|cohere|meta|mistral|ai21)\./i;

export function routeHasBedrockTarget(route: ActiveRoute | undefined): boolean {
  const targets = route?.latest_revision?.targets;
  if (!targets?.length) return false;
  return targets.some(
    (target) =>
      target.provider_name.toLowerCase().includes('bedrock') || bedrockModelPattern.test(target.provider_model.trim())
  );
}

export function inferImageMimeFromUrl(url: string): AllowedImageMimeType {
  try {
    const pathname = new URL(url).pathname.toLowerCase();
    if (pathname.endsWith('.png')) return 'image/png';
    if (pathname.endsWith('.webp')) return 'image/webp';
    if (pathname.endsWith('.gif')) return 'image/gif';
    if (pathname.endsWith('.jpg') || pathname.endsWith('.jpeg')) return 'image/jpeg';
  } catch {
    // Fall back to image/jpeg for non-standard URLs.
  }
  return 'image/jpeg';
}

export function formatAttachmentLabel(attachment: PlaygroundImageAttachment): string {
  if (attachment.filename?.trim()) return attachment.filename.trim();
  if (isDataImageUrl(attachment.url)) {
    const parsed = parseDataImageUrl(attachment.url);
    const subtype = parsed?.mimeType.split('/')[1]?.toUpperCase();
    return subtype ? `Pasted ${subtype} image` : 'Attached image';
  }
  try {
    const parsed = new URL(attachment.url);
    const tail = parsed.pathname.split('/').filter(Boolean).at(-1);
    return tail ? `${parsed.hostname}/${tail}` : parsed.hostname;
  } catch {
    return attachment.url;
  }
}
