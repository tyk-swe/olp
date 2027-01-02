import { describe, expect, it } from 'vitest';
import type { ActiveRoute } from '#lib/domain/routes/api.js';
import {
  MAX_PLAYGROUND_PAYLOAD_BYTES,
  formatAttachmentLabel,
  hasExternalImageUrls,
  inferImageMimeFromUrl,
  isAllowedImageMime,
  readImageFile,
  routeHasBedrockTarget,
  validateAttachmentList,
  validateImageUrl
} from './imageAttachments';

const sampleDataUrl =
  'data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=';

describe('imageAttachments helpers', () => {
  it('enforces the cross-provider MIME allowlist', () => {
    expect(isAllowedImageMime('image/jpeg')).toBe(true);
    expect(isAllowedImageMime('image/png')).toBe(true);
    expect(isAllowedImageMime('image/gif')).toBe(true);
    expect(isAllowedImageMime('image/webp')).toBe(true);
    expect(isAllowedImageMime('image/svg+xml')).toBe(false);
    expect(isAllowedImageMime('application/pdf')).toBe(false);
  });

  it('validates https:// image URLs and rejects insecure or malformed URLs', () => {
    expect(validateImageUrl('https://example.com/assets/diagram.png')).toEqual({
      ok: true,
      value: { url: 'https://example.com/assets/diagram.png', filename: 'diagram.png' }
    });
    expect(validateImageUrl('http://example.com/diagram.png')).toEqual({
      ok: false,
      error: 'Image URLs must use https://.'
    });
    expect(validateImageUrl('not-a-url')).toEqual({ ok: false, error: 'Enter a valid https:// image URL.' });
  });

  it('rejects a malformed percent escape and keeps a non-UTF-8 file name as written', () => {
    for (const name of ['a%zz.png', '50%.png']) {
      expect(validateImageUrl(`https://example.com/assets/${name}`)).toEqual({
        ok: false,
        error: 'Enter a valid https:// image URL.'
      });
    }
    expect(validateImageUrl('https://example.com/assets/caf%E9.png?size=50%')).toEqual({
      ok: true,
      value: { url: 'https://example.com/assets/caf%E9.png?size=50%', filename: 'caf%E9.png' }
    });
  });

  it('reads allowed image files to base64 data URLs and rejects unsupported MIME types or oversized files', async () => {
    const png = new File([new Uint8Array([137, 80, 78, 71])], 'shot.png', { type: 'image/png' });
    const ok = await readImageFile(png);
    expect(ok.ok).toBe(true);
    if (ok.ok) {
      expect(ok.value.mime_type).toBe('image/png');
      expect(ok.value.filename).toBe('shot.png');
      expect(ok.value.url.startsWith('data:image/png;base64,')).toBe(true);
    }

    const svg = new File(['<svg></svg>'], 'icon.svg', { type: 'image/svg+xml' });
    const badMime = await readImageFile(svg);
    expect(badMime.ok).toBe(false);
    if (!badMime.ok) {
      expect(badMime.error).toContain('Unsupported image type');
    }

    const huge = new File(['x'], 'huge.png', { type: 'image/png' });
    Object.defineProperty(huge, 'size', { value: MAX_PLAYGROUND_PAYLOAD_BYTES });
    const badSize = await readImageFile(huge);
    expect(badSize.ok).toBe(false);
    if (!badSize.ok) {
      expect(badSize.error).toContain('10 MiB');
    }
  });

  it('enforces at most 5 images per message', () => {
    const five = Array.from({ length: 5 }, (_, i) => ({ url: `https://example.com/${i}.png` }));
    expect(validateAttachmentList(five).ok).toBe(true);
    const six = [...five, { url: 'https://example.com/6.png' }];
    expect(validateAttachmentList(six)).toEqual({ ok: false, error: 'At most 5 images are allowed per message.' });
  });

  it('detects Bedrock route targets and external image URLs', () => {
    const bedrockRoute = {
      id: 'r1',
      slug: 'claude-bedrock',
      state: 'active',
      latest_revision: {
        targets: [{ provider_name: 'AWS Bedrock US', provider_model: 'anthropic.claude-3-5-sonnet-20241022-v2:0' }]
      }
    } as unknown as ActiveRoute;
    const openaiRoute = {
      id: 'r2',
      slug: 'gpt-vision',
      state: 'active',
      latest_revision: { targets: [{ provider_name: 'OpenAI Primary', provider_model: 'gpt-4o-mini' }] }
    } as unknown as ActiveRoute;

    expect(routeHasBedrockTarget(bedrockRoute)).toBe(true);
    expect(routeHasBedrockTarget(openaiRoute)).toBe(false);
    expect(hasExternalImageUrls([], [{ url: sampleDataUrl }])).toBe(false);
    expect(hasExternalImageUrls([], [{ url: 'https://example.com/a.png' }])).toBe(true);
    expect(inferImageMimeFromUrl('https://example.com/a.webp')).toBe('image/webp');
    expect(formatAttachmentLabel({ url: sampleDataUrl })).toBe('Pasted PNG image');
  });
});
