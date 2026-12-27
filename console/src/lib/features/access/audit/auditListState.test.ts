import { describe, expect, it } from 'vitest';
import { auditActorLabel, auditProblem, auditUrl, type AuditForm } from './auditListState';

const id = '123e4567-e89b-12d3-a456-426614174000';
const blank = auditUrl.state(new URLSearchParams());

describe('audit filters', () => {
  it.each([
    [{ outcome: 'unknown' }, 'Unknown audit outcome: unknown'],
    [{ actorType: 'robot' }, 'Unknown actor type: robot'],
    [
      { occurredAfter: '2025-04-02T00:00', occurredBefore: '2025-04-01T00:00' },
      'Occurred before must be later than occurred after.'
    ]
  ] satisfies [Partial<AuditForm>, string][])('rejects invalid filters %o', (fields, error) => {
    expect(auditProblem({ ...blank, ...fields })).toBe(error);
  });

  it('accepts actor_type, actor_management_token_id, and source_ip filters', () => {
    expect(
      auditProblem({ ...blank, actorType: 'management_token', actorManagementTokenId: id, sourceIp: '198.51.100.7' })
    ).toBeNull();
  });
});

describe('audit actor labels', () => {
  it.each([
    [{ actor_type: 'system' }, 'System'],
    [{ actor_type: 'management_token', actor_label: 'Automation' }, 'Token · Automation'],
    [{ actor_type: 'management_token', actor_management_token_id: id }, `Token · ${id}`],
    [{ actor_type: 'management_token' }, 'Token · unknown'],
    [{ actor_type: 'user', actor_label: 'Operator', actor_user_id: id }, 'Operator'],
    [{ actor_type: 'user', actor_user_id: id }, id],
    [{ actor_type: 'user' }, 'Unknown user']
  ] satisfies [Parameters<typeof auditActorLabel>[0], string][])('identifies the actor in an event', (actor, label) => {
    expect(auditActorLabel(actor)).toBe(label);
  });
});
