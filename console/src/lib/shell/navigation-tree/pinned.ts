import type { NavigationItem } from './types.js';
import { item, tab } from './helpers.js';

export const OVERVIEW: NavigationItem = item('Overview', '', 'overview');

export const PLAYGROUND: NavigationItem = item('Playground', 'playground', 'playground', undefined, {
  route: 'POST /api/v1/playground'
});

export const SETTINGS: NavigationItem = item(
  'Settings',
  'settings',
  'settings',
  'Installation-wide defaults that apply to every project',
  {
    tabs: [
      tab('General', 'settings/general', 'GET /api/v1/settings'),
      tab('Sign-in & security', 'settings/security', 'GET /api/v1/settings'),
      tab('Data retention', 'settings/retention', 'GET /api/v1/settings'),
      tab('Default routing', 'settings/routing', 'GET /api/v1/settings'),
      tab('Import & export', 'settings/configuration', 'GET /api/v1/configuration/export')
    ]
  }
);

export const PROFILE: NavigationItem = item('Your profile', 'settings/profile', 'access');
