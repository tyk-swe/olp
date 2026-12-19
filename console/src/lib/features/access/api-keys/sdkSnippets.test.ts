import { runInNewContext } from 'node:vm';
import { describe, expect, it, vi } from 'vitest';
import { sdkSnippet } from './sdkSnippets';

describe('API key SDK snippets', () => {
  const secret = 'key "quoted"';
  const endpoint = 'https://gateway.example.test';
  const route = 'route "quoted"';

  it('configures and calls the Anthropic client', async () => {
    const construct = vi.fn();
    const create = vi.fn().mockResolvedValue({});
    class Anthropic {
      messages = { create };

      constructor(options: { apiKey: string; baseURL: string }) {
        construct(options);
      }
    }
    const source = sdkSnippet({ sdk: 'anthropic', method: 'messages' }, secret, `${endpoint}/`, route).replace(
      /^import[^\n]+\n/,
      ''
    );
    const run = runInNewContext(`(async (Anthropic) => { ${source} })`) as (client: typeof Anthropic) => Promise<void>;
    await run(Anthropic);
    expect(construct).toHaveBeenCalledWith({ apiKey: secret, baseURL: `${endpoint}/anthropic` });
    expect(create).toHaveBeenCalledWith({
      model: route,
      max_tokens: 512,
      messages: [{ role: 'user', content: 'Hello' }]
    });
  });

  it('configures and calls the Gemini client', async () => {
    const construct = vi.fn();
    const generateContent = vi.fn().mockResolvedValue({});
    class GoogleGenAI {
      models = { generateContent };

      constructor(options: { apiKey: string; httpOptions: { baseUrl: string } }) {
        construct(options);
      }
    }
    const source = sdkSnippet({ sdk: 'gemini', method: 'generateContent' }, secret, `${endpoint}/`, route).replace(
      /^import[^\n]+\n/,
      ''
    );
    const run = runInNewContext(`(async (GoogleGenAI) => { ${source} })`) as (
      client: typeof GoogleGenAI
    ) => Promise<void>;
    await run(GoogleGenAI);
    expect(construct).toHaveBeenCalledWith({ apiKey: secret, httpOptions: { baseUrl: `${endpoint}/gemini` } });
    expect(generateContent).toHaveBeenCalledWith({ model: route, contents: 'Hello' });
  });
});
