import type { NavigationSection } from './types.js';
import { item, tab } from './helpers.js';

export const ACCESS_SECTION: NavigationSection = {
  label: 'Access',
  items: [
    item('API keys', 'keys', 'key', 'Keys that applications use to call the gateway', {
      route: 'GET /api/v1/api-keys'
    }),
    item('Projects', 'projects', 'folder', 'Groups of keys, routes and budgets owned by one team', {
      route: 'GET /api/v1/project-memberships'
    }),
    item('Organizations', 'organizations', 'building', 'The top level that projects belong to', {
      route: 'GET /api/v1/organizations'
    }),
    item('Members', 'members', 'access', 'People who can sign in to this console', {
      tabs: [
        tab('People', 'members/people', 'GET /api/v1/users'),
        tab('Invitations', 'members/invitations', 'GET /api/v1/invitations'),
        tab('Sessions', 'members/sessions', 'GET /api/v1/sessions')
      ]
    }),
    item('Identity', 'identity', 'id', 'Single sign-on, directory sync and machine identities', {
      tabs: [
        tab('Single sign-on', 'identity/sso', 'GET /api/v1/oidc/configuration'),
        tab('Directory sync', 'identity/scim', 'GET /api/v1/scim/groups'),
        tab('Workload identity', 'identity/workload', 'GET /api/v1/workload-issuers'),
        tab('Management tokens', 'identity/tokens', 'GET /api/v1/management-tokens')
      ]
    })
  ]
};
