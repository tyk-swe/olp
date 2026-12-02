import { expect, it, vi } from 'vitest';
import { json, serve } from '#lib/session/test/transport.js';
import type { ManagementOperation } from '#lib/management/requirements.js';
import { eventually } from '#test/eventually.js';
import {
  clickButton,
  findButton,
  mountWithState,
  setFieldValue
} from '#test/mount.js';
import PricingRevisionsPanel from './PricingRevisionsPanel.svelte';

function mountPanel(
  operations: ManagementOperation[],
  pending?: Promise<void>
) {
  const created = vi.fn<(body: unknown) => void>();
  serve(async (request) => {
    const path = new URL(request.url).pathname;
    if (request.method === 'POST') {
      created(await request.json());
      await pending;
      return json({ id: 'revision-1', revision: 1, prices: [] }, 201);
    }
    if (path === '/api/v1/auth/capabilities')
      return json({
        local_login_enabled: true,
        oidc_login_enabled: false,
        gateway_available: true,
        limits_enforced: true
      });
    if (path === '/api/v1/provider-kinds')
      return json({ items: [{ kind: 'openai', label: 'OpenAI' }] });
    if (path === '/api/v1/provider-vendors') return json([]);
    return json({ items: [], next_cursor: null });
  }, operations);
  const { target } = mountWithState(
    PricingRevisionsPanel,
    {},
    { attach: true }
  );
  return { target, created };
}

const submit = 'Create pricing revision';

it('posts every price component the form collects under its own field', async () => {
  const { target, created } = mountPanel(['usage', 'settings']);
  await eventually(() =>
    expect(findButton(target, submit)?.disabled).toBe(false)
  );
  const type = (label: string, value: string) => {
    const newest = [...target.querySelectorAll('label')]
      .filter((item) => item.textContent?.trim() === label)
      .at(-1);
    setFieldValue(newest!.control as HTMLInputElement, value);
  };
  const flat = [
    ['input_per_million', 'Input / million', '1.01'],
    ['cached_input_per_million', 'Cached input / million', '1.02'],
    ['cache_write_input_per_million', 'Cache write / million', '1.03'],
    ['cache_write_5m_input_per_million', 'Cache write 5m / million', '1.04'],
    ['cache_write_1h_input_per_million', 'Cache write 1h / million', '1.05'],
    ['output_per_million', 'Output / million', '1.06'],
    ['unit_price', 'Media unit price', '1.07'],
    ['audio_input_per_million', 'Audio input / million', '1.08'],
    ['cached_audio_input_per_million', 'Cached audio input / million', '1.09'],
    ['audio_output_per_million', 'Audio output / million', '1.10'],
    ['image_input_per_million', 'Image input / million', '1.11'],
    ['cached_image_input_per_million', 'Cached image input / million', '1.12'],
    ['image_output_per_million', 'Image output / million', '1.13'],
    ['per_request', 'Per-request fee', '1.14'],
    ['training_per_million', 'Training / million tokens', '1.15'],
    ['storage_per_gib_day', 'Storage / GiB-day', '1.16'],
    [
      'cache_storage_per_million_token_hour',
      'Cache storage / million token-hours',
      '1.17'
    ],
    ['batch_multiplier', 'Batch multiplier', '0.50']
  ];
  const tierRates = [
    ['input_per_million', 'Input per million', '2.01'],
    ['cached_input_per_million', 'Cached input per million', '2.02'],
    ['cache_write_input_per_million', 'Cache write input per million', '2.03'],
    [
      'cache_write_5m_input_per_million',
      'Cache write 5m input per million',
      '2.04'
    ],
    [
      'cache_write_1h_input_per_million',
      'Cache write 1h input per million',
      '2.05'
    ],
    ['output_per_million', 'Output per million', '2.06'],
    ['audio_input_per_million', 'Audio input per million', '2.07'],
    [
      'cached_audio_input_per_million',
      'Cached audio input per million',
      '2.08'
    ],
    ['audio_output_per_million', 'Audio output per million', '2.09'],
    ['image_input_per_million', 'Image input per million', '2.10'],
    [
      'cached_image_input_per_million',
      'Cached image input per million',
      '2.11'
    ],
    ['image_output_per_million', 'Image output per million', '2.12']
  ];

  type('Upstream model', ' example-model ');
  type('Currency', 'eur');
  type('Effective at', '2027-01-02T03:04');
  flat.forEach(([, label, value]) => type(label, value));

  clickButton(target, 'Add container tier');
  type('Container memory tier', '4g');
  type('Fee per session', '0.03');

  clickButton(target, 'Add tool fee');
  type('Tool name', 'removed_tool');
  clickButton(target, 'Add tool fee');
  type('Tool name', 'web_search');
  type('Fee', '0.01');
  clickButton(target.querySelector('[aria-label="Tool fees"]')!, 'Remove');

  clickButton(target, 'Add tier');
  type('Above input tokens', '200000');
  tierRates.forEach(([, label, value]) => type(label, value));

  type('Window time zone', 'America/New_York');
  clickButton(target, 'Add window period');
  clickButton(target, 'Tue');
  clickButton(target, 'Mon');
  type('Start', '00:00');
  type('End', '06:00');
  type('Multiplier', '0.75');

  clickButton(target, submit);

  const entered = (rows: string[][]) =>
    Object.fromEntries(rows.map(([field, , value]) => [field, value]));
  await eventually(() =>
    expect(created).toHaveBeenCalledExactlyOnceWith({
      effective_at: new Date('2027-01-02T03:04').toISOString(),
      prices: [
        {
          provider_kind: 'openai',
          vendor_id: null,
          provider_id: null,
          model: 'example-model',
          operation: 'generation',
          currency: 'EUR',
          ...entered(flat),
          container_per_session: { '4g': '0.03' },
          tool_calls: { web_search: '0.01' },
          tiers: [{ above_input_tokens: 200000, ...entered(tierRates) }],
          windows: {
            time_zone: 'America/New_York',
            periods: [
              { days: [1, 2], start: '00:00', end: '06:00', multiplier: '0.75' }
            ]
          }
        }
      ]
    })
  );
});

it('keeps every control read only for a role that cannot change prices', async () => {
  const { target } = mountPanel(['usage']);
  await eventually(() =>
    expect(target.querySelector('option[value="openai"]')).not.toBeNull()
  );
  const controls = [
    ...findButton(target, submit)!.form!.querySelectorAll(
      'input, select, button'
    )
  ];
  expect(controls.length).toBeGreaterThan(20);
  expect(controls.filter((control) => !control.matches(':disabled'))).toEqual(
    []
  );
});

it('keeps a tool fee edited after the submitted revision was sent', async () => {
  const response = Promise.withResolvers<void>();
  const { target, created } = mountPanel(
    ['usage', 'settings'],
    response.promise
  );
  await eventually(() =>
    expect(findButton(target, submit)?.disabled).toBe(false)
  );
  const field = (id: string) =>
    target.querySelector<HTMLInputElement>(`#${id}`)!;
  setFieldValue(field('price-model'), 'example-model');
  clickButton(target, 'Add tool fee');
  setFieldValue(field('price-tool-name-0'), 'example_tool');
  setFieldValue(field('price-tool-fee-0'), '0.01');
  clickButton(target, submit);
  await eventually(() =>
    expect(created).toHaveBeenCalledExactlyOnceWith(
      expect.objectContaining({
        prices: [
          expect.objectContaining({ tool_calls: { example_tool: '0.01' } })
        ]
      })
    )
  );
  setFieldValue(field('price-tool-fee-0'), '0.02');
  response.resolve();
  await eventually(() =>
    expect(findButton(target, submit)?.disabled).toBe(false)
  );
  expect(field('price-tool-fee-0')?.value).toBe('0.02');
});
