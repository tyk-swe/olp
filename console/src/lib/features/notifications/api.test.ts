import { assert, describe, expect, it, vi } from 'vitest';
import { json, route, serve } from '#lib/session/test/transport.js';
import {
  createDestinationInput,
  editDestinationDraft,
  newDestinationDraft,
  validateDestinationChange
} from './destinationDraft';
import { createRuleInput, newRuleDraft, validateRuleChange } from './ruleDraft';
import { createDestination, createRule, updateDestination, updateRule } from './api';
import { makeDestination, makeRule } from './test/fixtures';

const destination = makeDestination();
const rule = makeRule();

const destinationInput = { name: destination.name, url: destination.url };
const ruleInput = { name: rule.name, event: rule.event, destination_id: destination.id };

describe.each([
  {
    resource: 'destinations',
    record: destination,
    input: destinationInput,
    create: (requestId: string) => createDestination(destinationInput, requestId),
    disable: () => updateDestination(destination, { enabled: false })
  },
  {
    resource: 'rules',
    record: rule,
    input: ruleInput,
    create: (requestId: string) => createRule(ruleInput, requestId),
    disable: () => updateRule(rule, { enabled: false })
  }
])('notification $resource', ({ resource, record, input, create, disable }) => {
  const path = `/api/v1/notifications/${resource}`;

  it('creates with a request ID', async () => {
    const requestId = `${resource}-request`;
    serve(async (request) => {
      route(request, 'POST', path);
      expect(request.headers.get('Idempotency-Key')).toBe(requestId);
      expect(request.headers.get('If-Match')).toBeNull();
      expect(await request.json()).toEqual(input);
      return json(record);
    });
    expect(await create(requestId)).toEqual(record);
  });

  it('updates with the saved etag', async () => {
    const reply = { ...record, enabled: false };
    serve(async (request) => {
      route(request, 'PATCH', `${path}/${record.id}`);
      expect(request.headers.get('Idempotency-Key')).toBeNull();
      expect(request.headers.get('If-Match')).toBe(`"${record.etag}"`);
      expect(await request.json()).toEqual({ enabled: false });
      return json(reply);
    });
    expect(await disable()).toEqual(reply);
  });
});

describe('notification draft requests', () => {
  it('sends email configuration and replaces only explicitly supplied credentials', async () => {
    const email = {
      ...destination,
      type: 'email' as const,
      configuration: {
        From: ' sender@example.test ',
        TO: ['"Alerts, On Call" <first@example.test>', 'second@example.test'],
        Subject_Prefix: ' alerts '
      }
    };
    const draft = editDestinationDraft(email);
    const base = {
      name: destination.name,
      url: destination.url,
      configuration: {
        from: 'sender@example.test',
        to: ['"Alerts, On Call" <first@example.test>', 'second@example.test'],
        subject_prefix: 'alerts'
      }
    };
    const credentials = { username: 'mail-user', password: 'secret' };
    for (const { raw, clear, body } of [
      { raw: '', clear: false, body: base },
      { raw: JSON.stringify(credentials), clear: false, body: { ...base, secret: credentials } },
      { raw: '{}', clear: false, body: { ...base, secret: {} } },
      { raw: 'null', clear: false, body: { ...base, secret: null } },
      { raw: '', clear: true, body: { ...base, secret: null } }
    ]) {
      const checked = validateDestinationChange(draft, raw, clear);
      assert(checked.ok);
      serve(async (request) => {
        expect(await request.json()).toEqual(body);
        return json(email);
      });
      await updateDestination(email, checked.value);
    }
    expect(validateDestinationChange(draft, '{"username":7}', false)).toEqual({
      ok: false,
      fieldErrors: { secret: 'SMTP credentials must contain a username and password.' }
    });
  });

  it('keeps transport-specific credentials out of unrelated destination fields', async () => {
    const input = createDestinationInput({
      type: 'slack',
      name: ' Chat ',
      url: ' https://fallback.example.test ',
      projectId: '',
      webhookUrl: ' https://chat.example.test/secret '
    });
    serve(async (request) => {
      expect(await request.json()).toEqual({
        type: 'slack',
        name: 'Chat',
        url: 'https://fallback.example.test',
        project_id: null,
        secret: { webhook_url: 'https://chat.example.test/secret' }
      });
      return json({ ...destination, type: 'slack' });
    });
    await createDestination(input, 'chat-create');
  });

  it('preserves decimal rule thresholds and sends integer sampling windows', async () => {
    const draft = {
      ...newRuleDraft('provider.error_rate', { name: ' Error rate ', destinationId: destination.id, projectId: '' }),
      values: { threshold: '0.0500', recovery_threshold: '0.0100', window_seconds: '120', minimum_samples: '5' }
    };
    const body = {
      name: 'Error rate',
      destination_id: destination.id,
      configuration: { threshold: '0.0500', recovery_threshold: '0.0100', window_seconds: 120, minimum_samples: 5 }
    };
    const checked = createRuleInput(draft);
    assert(checked.ok);
    serve(async (request) => {
      expect(await request.json()).toEqual({ ...body, event: 'provider.error_rate' });
      return json(rule);
    });
    await createRule(checked.value, 'rate-create');
    expect(validateRuleChange(draft.name, draft.destinationId, draft)).toEqual({ ok: true, value: body });
    expect(
      validateRuleChange(draft.name, draft.destinationId, { ...draft, values: { window_seconds: '1.5' } })
    ).toEqual({ ok: false, fieldErrors: { window_seconds: 'Window seconds must be a whole number.' } });
  });
});

it('writes only the subject and scope supported by the selected rule event', async () => {
  const key = newRuleDraft('key.expiring', {
    name: 'Key expiry',
    destinationId: destination.id,
    projectId: 'project-id'
  });
  assert(key.event === 'key.expiring');
  const selected = createRuleInput({ ...key, subjectId: 'key-id' });
  assert(selected.ok);
  const writes = vi.fn<(request: Request) => Response>(() => json(rule));
  serve(writes);
  await createRule(selected.value, 'key-expiry');
  const installation = createRuleInput(newRuleDraft('provider.grant.lapsed', key));
  assert(installation.ok);
  await createRule(installation.value, 'provider-grant');
  expect(await Promise.all(writes.mock.calls.map(([request]) => request.json()))).toEqual([
    {
      name: 'Key expiry',
      event: 'key.expiring',
      destination_id: destination.id,
      project_id: 'project-id',
      subject_kind: 'api_key',
      subject_id: 'key-id'
    },
    { name: 'Key expiry', event: 'provider.grant.lapsed', destination_id: destination.id }
  ]);
});

it('requires a project and preserves spike thresholds', () => {
  const draft = newRuleDraft('spend.spike', { name: 'Spend spike', destinationId: destination.id, projectId: '' });
  expect(createRuleInput(draft)).toEqual({ ok: false, fieldErrors: {}, formError: 'Choose a project.' });
  const scoped = createRuleInput({
    ...draft,
    projectId: 'project-id',
    values: { baseline_days: '21', minimum_history_days: '10', increase_percent: '75.50', minimum_increase: '25.00' }
  });
  expect(scoped).toEqual({
    ok: true,
    value: {
      name: 'Spend spike',
      event: 'spend.spike',
      destination_id: destination.id,
      project_id: 'project-id',
      configuration: {
        baseline_days: 21,
        minimum_history_days: 10,
        increase_percent: '75.50',
        minimum_increase: '25.00'
      }
    }
  });
});

it('clears channel credentials when the destination type changes', () => {
  const email = {
    type: 'email' as const,
    name: 'Mail',
    url: 'smtp+starttls://mail.example.test:587',
    projectId: '',
    username: 'mail-user',
    password: 'mail-password',
    from: 'sender@example.test',
    to: 'recipient@example.test',
    subjectPrefix: '',
    caCertificate: ''
  };
  const switched = newDestinationDraft('webhook', email);
  expect(JSON.stringify(switched)).not.toContain(email.password);
  expect(createDestinationInput(switched).secret).toBeNull();
});
