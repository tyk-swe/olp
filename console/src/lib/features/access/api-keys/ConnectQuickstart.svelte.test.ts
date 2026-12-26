import { flushSync } from 'svelte';
import { describe, expect, it } from 'vitest';
import { mountWithState } from '#test/mount.js';
import ConnectQuickstart from './ConnectQuickstart.svelte';

describe('ConnectQuickstart', () => {
  it('switches across all 8 targets, updates base URLs, and defaults to $OLP_API_KEY', () => {
    const { target } = mountWithState(
      ConnectQuickstart,
      {
        route: 'chat-prod',
        endpoint: 'https://gateway.example.test',
        sdks: [
          { sdk: 'openai', method: 'chat.completions' },
          { sdk: 'anthropic', method: 'messages' },
          { sdk: 'gemini', method: 'generateContent' }
        ]
      },
      { attach: true }
    );

    const radios = [...target.querySelectorAll<HTMLInputElement>('input[type="radio"]')];
    expect(radios.map((radio) => radio.value)).toEqual([
      'curl',
      'openai-python',
      'openai-ts',
      'anthropic-ts',
      'anthropic-python',
      'gemini-ts',
      'langchain',
      'vercel-ai'
    ]);

    expect(target.querySelector('.base-url-row code')?.textContent).toBe('https://gateway.example.test/v1');
    expect(target.querySelector('pre')?.textContent).toContain('$OLP_API_KEY');
    expect(target.querySelector('pre')?.textContent).toContain('chat-prod');

    const anthropicPy = radios.find((radio) => radio.value === 'anthropic-python')!;
    anthropicPy.click();
    flushSync();
    expect(target.querySelector('.base-url-row code')?.textContent).toBe('https://gateway.example.test/anthropic');
    expect(target.querySelector('pre')?.textContent).toContain('from anthropic import Anthropic');

    const geminiTs = radios.find((radio) => radio.value === 'gemini-ts')!;
    geminiTs.click();
    flushSync();
    expect(target.querySelector('.base-url-row code')?.textContent).toBe('https://gateway.example.test/gemini');
    expect(target.querySelector('pre')?.textContent).toContain('GoogleGenAI');

    const vercelAi = radios.find((radio) => radio.value === 'vercel-ai')!;
    vercelAi.click();
    flushSync();
    expect(target.querySelector('.base-url-row code')?.textContent).toBe('https://gateway.example.test/v1');
    expect(target.querySelector('pre')?.textContent).toContain('@ai-sdk/openai');
  });

  it('filters targets to cURL, OpenAI Python, and OpenAI TypeScript for embeddings-only routes', () => {
    const { target } = mountWithState(
      ConnectQuickstart,
      {
        route: 'embed-prod',
        secret: 'olp_live_secret',
        endpoint: 'https://gateway.example.test',
        sdks: [{ sdk: 'openai', method: 'embeddings' }]
      },
      { attach: true }
    );

    const radios = [...target.querySelectorAll<HTMLInputElement>('input[type="radio"]')];
    expect(radios.map((radio) => radio.value)).toEqual(['curl', 'openai-python', 'openai-ts']);
    expect(target.querySelector('pre')?.textContent).toContain('olp_live_secret');
    expect(target.querySelector('pre')?.textContent).toContain('/v1/embeddings');
  });
});
