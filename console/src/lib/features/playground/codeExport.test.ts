import { describe, expect, it } from 'vitest';
import { generateCodeSnippet, type CodeExportInput } from './codeExport';

const sampleInput: CodeExportInput = {
  model: 'support-chat',
  surface: 'openai',
  system: 'You are a concise support engineer.',
  messages: [
    { role: 'user', content: 'Why HTTP 429?' },
    { role: 'assistant', content: 'Check Retry-After.' },
    { role: 'user', content: 'Show a curl command.' }
  ],
  temperature: 0.2,
  topP: 0.9,
  maxOutputTokens: 1024,
  stream: true,
  baseUrl: 'https://proxy.example.com'
};

describe('generateCodeSnippet', () => {
  it('generates OpenAI curl, Python, and TypeScript snippets with system, messages, and parameters', () => {
    const curl = generateCodeSnippet('curl', sampleInput);
    expect(curl).toContain('https://proxy.example.com/v1/chat/completions');
    expect(curl).toContain('"model": "support-chat"');
    expect(curl).toContain('"role": "system"');
    expect(curl).toContain('"top_p": 0.9');
    expect(curl).toContain('"stream": true');

    const py = generateCodeSnippet('python', sampleInput);
    expect(py).toContain('from openai import OpenAI');
    expect(py).toContain('base_url="https://proxy.example.com/v1"');
    expect(py).toContain('model="support-chat"');
    expect(py).toContain('top_p=0.9');
    expect(py).toContain('stream=True');

    const ts = generateCodeSnippet('typescript', sampleInput);
    expect(ts).toContain("import OpenAI from 'openai'");
    expect(ts).toContain('"model": "support-chat"');
    expect(ts).toContain('"max_completion_tokens": 1024');
  });

  it('generates Anthropic snippets targeting /v1/messages', () => {
    const anthropicInput: CodeExportInput = { ...sampleInput, surface: 'anthropic', stream: false };
    expect(generateCodeSnippet('curl', anthropicInput)).toContain('https://proxy.example.com/v1/messages');
    expect(generateCodeSnippet('curl', anthropicInput)).toContain('"system": "You are a concise support engineer."');
    expect(generateCodeSnippet('python', anthropicInput)).toContain('from anthropic import Anthropic');
    expect(generateCodeSnippet('typescript', anthropicInput)).toContain("import Anthropic from '@anthropic-ai/sdk'");
  });

  it('generates Gemini snippets targeting /v1beta/models/:route', () => {
    const geminiInput: CodeExportInput = { ...sampleInput, surface: 'gemini', stream: true };
    const curl = generateCodeSnippet('curl', geminiInput);
    expect(curl).toContain('https://proxy.example.com/v1beta/models/support-chat:streamGenerateContent?alt=sse');
    expect(curl).toContain('"systemInstruction"');
    expect(curl).toContain('"role": "model"');
    expect(generateCodeSnippet('python', geminiInput)).toContain('httpx.post');
    expect(generateCodeSnippet('typescript', geminiInput)).toContain('x-goog-api-key');
  });
});
