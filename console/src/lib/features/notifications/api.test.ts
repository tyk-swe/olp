import { describe, expect, it } from 'vitest';
import { json, route, serve } from '#lib/session/test/transport.js';
import {
  createDestinationInput,
  editDestinationDraft,
  newDestinationDraft,
  parseDestinationSecret,
  updateDestinationInput
} from './destinationDraft';
import { createRuleInput, newRuleConfiguration, newRuleDraft, parseRuleConfiguration } from './ruleDraft';
import {
  createNotificationDestination,
  createNotificationRule,
  updateNotificationDestination,
  updateNotificationRule
} from './api';
import { notificationDestination, notificationRule } from './test/fixtures';

const destination = notificationDestination();
const rule = notificationRule();

describe('notification API', () => {
  const destinationInput = { name: destination.name, url: destination.url };
  const ruleInput = { name: rule.name, event: rule.event, destination_id: destination.id };

  it.each([
    [
      'destination creation',
      'POST',
      '/api/v1/notifications/destinations',
      'destination-request',
      null,
      destinationInput,
      destination,
      () => createNotificationDestination(destinationInput, 'destination-request')
    ],
    [
      'rule creation',
      'POST',
      '/api/v1/notifications/rules',
      'rule-request',
      null,
      ruleInput,
      rule,
      () => createNotificationRule(ruleInput, 'rule-request')
    ],
    [
      'destination update',
      'PATCH',
      `/api/v1/notifications/destinations/${destination.id}`,
      null,
      destination.etag,
      { enabled: false },
      { ...destination, enabled: false },
      () => updateNotificationDestination(destination, { enabled: false })
    ],
    [
      'rule update',
      'PATCH',
      `/api/v1/notifications/rules/${rule.id}`,
      null,
      rule.etag,
      { enabled: false },
      { ...rule, enabled: false },
      () => updateNotificationRule(rule, { enabled: false })
    ]
  ] as const)('sends %s with its write identity', async (_name, method, path, idempotency, etag, body, reply, run) => {
    serve(async (request) => {
      route(request, method, path);
      expect(request.headers.get('Idempotency-Key')).toBe(idempotency);
      expect(request.headers.get('If-Match')).toBe(etag === null ? null : `"${etag}"`);
      expect(await request.json()).toEqual(body);
      return json(reply);
    });

    expect(await run()).toEqual(reply);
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
    const kept = parseDestinationSecret(email.type, '', false);
    expect(kept.kind).toBe('valid');
    if (kept.kind !== 'valid') return;
    const requests: unknown[] = [];
    serve(async (request) => {
      requests.push(await request.json());
      return json(email);
    });
    await updateNotificationDestination(email, updateDestinationInput(draft, kept.change));
    const replacement = parseDestinationSecret(email.type, '{"username":"mail-user","password":"secret"}', false);
    expect(replacement.kind).toBe('valid');
    if (replacement.kind !== 'valid') return;
    await updateNotificationDestination(email, updateDestinationInput(draft, replacement.change));
    const configuration = {
      from: 'sender@example.test',
      to: ['"Alerts, On Call" <first@example.test>', 'second@example.test'],
      subject_prefix: 'alerts'
    };
    expect(requests).toEqual([
      { name: destination.name, url: destination.url, configuration },
      {
        name: destination.name,
        url: destination.url,
        configuration,
        secret: { username: 'mail-user', password: 'secret' }
      }
    ]);
    for (const raw of ['{}', 'null']) {
      const change = parseDestinationSecret(email.type, raw, false);
      expect(change.kind).toBe('valid');
      if (change.kind !== 'valid') continue;
      expect(updateDestinationInput(draft, change.change).secret).toEqual(JSON.parse(raw));
    }
    expect(parseDestinationSecret(email.type, '{"username":7}', false).kind).toBe('invalid');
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
    await createNotificationDestination(input, 'chat-create');
  });

  it('preserves decimal rule thresholds and sends integer sampling windows', async () => {
    const parsed = parseRuleConfiguration({
      ...newRuleConfiguration('provider.error_rate'),
      values: { threshold: '0.0500', recovery_threshold: '0.0100', window_seconds: '120', minimum_samples: '5' }
    });
    expect(parsed.ok).toBe(true);
    if (!parsed.ok) return;
    serve(async (request) => {
      const body = await request.json();
      expect(body.configuration).toEqual({
        threshold: '0.0500',
        recovery_threshold: '0.0100',
        window_seconds: 120,
        minimum_samples: 5
      });
      return json(rule);
    });
    await createNotificationRule(
      { name: 'Error rate', event: 'provider.error_rate', destination_id: destination.id, configuration: parsed.value },
      'rate-create'
    );
    expect(
      parseRuleConfiguration({ ...newRuleConfiguration('provider.error_rate'), values: { window_seconds: '1.5' } })
    ).toEqual({ ok: false, fieldErrors: { window_seconds: 'Window seconds must be a whole number.' } });
  });
});

it('writes only the subject and scope supported by the selected rule event', async () => {
  const key = newRuleDraft('key.expiring', {
    name: 'Key expiry',
    destinationId: destination.id,
    projectId: 'project-id'
  });
  expect(key.event).toBe('key.expiring');
  if (key.event !== 'key.expiring') return;
  const selected = createRuleInput({ ...key, subjectId: 'key-id' });
  expect(selected.ok).toBe(true);
  if (!selected.ok) return;
  const requests: unknown[] = [];
  serve(async (request) => {
    requests.push(await request.json());
    return json(rule);
  });
  await createNotificationRule(selected.value, 'key-expiry');
  const installation = createRuleInput(newRuleDraft('provider.grant.lapsed', key));
  expect(installation.ok).toBe(true);
  if (!installation.ok) return;
  await createNotificationRule(installation.value, 'provider-grant');
  expect(requests).toEqual([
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
  expect(scoped.ok).toBe(true);
  if (!scoped.ok) return;
  expect(scoped.value).toEqual({
    name: 'Spend spike',
    event: 'spend.spike',
    destination_id: destination.id,
    project_id: 'project-id',
    configuration: { baseline_days: 21, minimum_history_days: 10, increase_percent: '75.50', minimum_increase: '25.00' }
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
