import { describe, expect, it } from 'vitest';
import { json, route, serve } from '#lib/session/test/transport.js';
import { createDestinationInput, newDestinationDraft } from './destinationDraft';
import { createRuleInput, newRuleDraft } from './ruleDraft';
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
