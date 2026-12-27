import { flushSync } from 'svelte';
import { describe, expect, it, vi } from 'vitest';
import { mountWithState } from '#test/mount.js';
import type { RequestDetail } from './api.js';
import RequestCodeExportDialog from './RequestCodeExportDialog.svelte';

function makeRequestDetail(overrides: Partial<RequestDetail> = {}): RequestDetail {
  return {
    id: '123e4567-e89b-12d3-a456-426614174000',
    trace_id: '0123456789abcdef0123456789abcdef',
    runtime_generation_id: 'gen-1',
    api_key_id: 'key-1',
    origin: 'caller',
    parent_request_id: null,
    route: 'support-chat',
    operation: 'generation',
    surface: 'openai-chat',
    started_at: '2026-01-01T12:00:00Z',
    completed_at: '2026-01-01T12:00:01Z',
    status_code: 200,
    error_class: null,
    total_latency_ms: 420,
    first_byte_ms: 110,
    attempt_count: 1,
    input_tokens: 120,
    output_tokens: 45,
    cached_input_tokens: 0,
    cache_write_input_tokens: 0,
    cache_write_5m_input_tokens: 0,
    cache_write_1h_input_tokens: 0,
    audio_input_tokens: 0,
    cached_audio_input_tokens: 0,
    audio_output_tokens: 0,
    image_input_tokens: 0,
    cached_image_input_tokens: 0,
    image_output_tokens: 0,
    training_tokens: 0,
    storage_byte_seconds: null,
    cache_token_seconds: null,
    cache_result: null,
    estimated_cost: '0.0012',
    charge: '0.0015',
    currency: 'USD',
    unpriced: false,
    usage_complete: true,
    end_user_digest: '',
    payload_captured: false,
    feedback_count: 0,
    feedback_score: null,
    feedback: [],
    attribution: {},
    attempts: [],
    ...overrides
  };
}

describe('RequestCodeExportDialog', () => {
  it('renders route and surface pills, template note, accessible CodeBlock, and switches languages', () => {
    const { target } = mountWithState(
      RequestCodeExportDialog,
      {
        data: makeRequestDetail(),
        routeSlug: 'support-chat',
        playgroundHref: '/playground?route=support-chat&surface=openai',
        onClose: vi.fn()
      },
      { attach: true }
    );

    const pills = Array.from(target.querySelectorAll('.surface-pill')).map((el) => el.textContent?.trim());
    expect(pills).toEqual(['support-chat', 'openai']);
    expect(target.querySelector('.template-note')?.textContent?.trim()).toBe('Template only · uses $OLP_API_KEY');

    const snippet = target.querySelector<HTMLElement>('[data-testid="export-code-snippet"]');
    expect(snippet).not.toBeNull();
    expect(snippet?.tagName).toBe('PRE');
    expect(snippet?.classList.contains('code-block')).toBe(true);
    expect(snippet?.getAttribute('role')).toBe('region');
    expect(snippet?.getAttribute('aria-label')).toBe('Exported code snippet');
    expect(snippet?.getAttribute('tabindex')).toBe('0');
    expect(snippet?.style.maxHeight).toBe('26rem');
    expect(snippet?.textContent).toContain('curl -X POST');
    expect(snippet?.textContent).toContain('support-chat');
    expect(snippet?.textContent).toContain('Replace with your test prompt.');

    const pythonRadio = target.querySelector<HTMLInputElement>(
      'input[type="radio"][name="request-export-language"][value="python"]'
    )!;
    pythonRadio.click();
    flushSync();
    expect(snippet?.textContent).toContain('from openai import OpenAI');
    expect(snippet?.textContent).toContain('model="support-chat"');

    const tsRadio = target.querySelector<HTMLInputElement>(
      'input[type="radio"][name="request-export-language"][value="typescript"]'
    )!;
    tsRadio.click();
    flushSync();
    expect(snippet?.textContent).toContain("import OpenAI from 'openai'");
  });

  it('omits the route pill when both routeSlug and data.route are empty', () => {
    const { target } = mountWithState(
      RequestCodeExportDialog,
      { data: makeRequestDetail({ route: '', surface: 'anthropic-messages' }), routeSlug: '   ', onClose: vi.fn() },
      { attach: true }
    );

    const pills = Array.from(target.querySelectorAll('.surface-pill')).map((el) => el.textContent?.trim());
    expect(pills).toEqual(['anthropic']);
    expect(target.querySelector('[data-testid="export-code-snippet"]')?.textContent).toContain('your-route-slug');
  });

  it('renders the unsupported surface fallback without language switcher or CodeBlock', () => {
    const { target } = mountWithState(
      RequestCodeExportDialog,
      {
        data: makeRequestDetail({ surface: 'custom-rpc' }),
        routeSlug: 'support-chat',
        playgroundHref: '/playground?route=support-chat',
        onClose: vi.fn()
      },
      { attach: true }
    );

    expect(target.querySelector('input[type="radio"]')).toBeNull();
    expect(target.querySelector('[data-testid="export-code-snippet"]')).toBeNull();
    expect(target.textContent).toContain('This request used the "custom-rpc" surface');
    const playgroundLink = target.querySelector<HTMLAnchorElement>('a[href="/playground?route=support-chat"]');
    expect(playgroundLink?.textContent?.trim()).toBe('Open in Playground');
  });

  it('renders the non-generation operation fallback and omits Playground link when playgroundHref is null', () => {
    const { target } = mountWithState(
      RequestCodeExportDialog,
      {
        data: makeRequestDetail({ operation: 'embeddings', surface: 'openai' }),
        routeSlug: 'embed-route',
        playgroundHref: null,
        onClose: vi.fn()
      },
      { attach: true }
    );

    expect(target.querySelector('input[type="radio"]')).toBeNull();
    expect(target.querySelector('[data-testid="export-code-snippet"]')).toBeNull();
    expect(target.textContent).toContain('Code export generates chat and generation templates only.');
    expect(target.textContent).toContain('Embeddings');
    expect(target.querySelector('a')).toBeNull();
  });
});
