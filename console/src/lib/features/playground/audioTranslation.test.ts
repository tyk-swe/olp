import { afterEach, describe, expect, it, vi } from 'vitest';
import { gatewayFetch } from '#lib/management/gateway.js';
import { translateAudio } from './audioTranslation';

vi.mock('#lib/management/gateway.js', () => ({ gatewayFetch: vi.fn() }));

const sampleFile = new File(['audio'], 'audio.wav', { type: 'audio/wav' });

afterEach(() => vi.clearAllMocks());

describe('translateAudio', () => {
  it.each([
    { name: 'an invalid route slug', route: '../other', reason: 'active published route slug' },
    { name: 'a route longer than 256 characters', route: 'a'.repeat(257), reason: 'active published route slug' },
    { name: 'a blank key', key: '   ', reason: 'inference API key' },
    { name: 'a key containing a newline', key: 'sk_test\ninjected', reason: 'inference API key' },
    { name: 'a key longer than 4096 characters', key: 'a'.repeat(4097), reason: 'inference API key' },
    {
      name: 'an empty audio file',
      file: new File([], 'empty.wav', { type: 'audio/wav' }),
      reason: 'nonempty audio file'
    },
    { name: 'a temperature below zero', temperature: '-0.1', reason: 'between 0 and 1' },
    { name: 'a temperature above one', temperature: '1.1', reason: 'between 0 and 1' },
    { name: 'a non-numeric temperature', temperature: 'warm', reason: 'between 0 and 1' }
  ])('rejects $name before dispatch', async (input) => {
    await expect(
      translateAudio(
        input.route ?? 'audio-route',
        input.key ?? 'olp_test',
        input.file ?? sampleFile,
        '',
        input.temperature ?? '',
        'json'
      )
    ).rejects.toThrow(input.reason);
    expect(gatewayFetch).not.toHaveBeenCalled();
  });

  it('reports HTTP failure without exposing the upstream error body', async () => {
    vi.mocked(gatewayFetch).mockResolvedValueOnce(new Response('secret provider failure', { status: 415 }));

    await expect(translateAudio('audio-route', 'olp_test', sampleFile, '', '', 'text')).rejects.toThrow(
      'Audio translation failed (415).'
    );
  });
});
