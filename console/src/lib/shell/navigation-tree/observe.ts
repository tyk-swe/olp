import type { NavigationSection } from './types.js';
import { item, tab } from './helpers.js';

export const OBSERVE_SECTION: NavigationSection = {
  label: 'Observe',
  items: [
    item('Requests', 'requests', 'request', 'Every request the gateway handled', { route: 'GET /api/v1/requests' }),
    item('Media jobs', 'media-jobs', 'media', 'Long-running image, video and batch jobs', {
      route: 'GET /api/v1/media-jobs'
    }),
    item(
      'Provider resources',
      'provider-resources',
      'box',
      'Files, vector stores and other objects created at providers',
      { route: 'GET /api/v1/provider-resources' }
    ),
    item('Notifications', 'notifications', 'bell', 'Alerts sent when budgets or keys need attention', {
      tabs: [
        tab('Destinations', 'notifications/destinations', 'GET /api/v1/notifications/destinations'),
        tab('Rules', 'notifications/rules', 'GET /api/v1/notifications/rules'),
        tab('Delivery log', 'notifications/deliveries', 'GET /api/v1/notifications/deliveries')
      ]
    }),
    item('Exports', 'exports', 'export', 'Send logs, traces and signed usage records to other systems', {
      tabs: [
        tab('Telemetry', 'exports/telemetry', 'GET /api/v1/observability/sinks'),
        tab('Prompt capture', 'exports/capture', 'GET /api/v1/observability/capture-policies'),
        tab('Signed usage records', 'exports/signed', 'GET /api/v1/sinks')
      ]
    }),
    item('Health', 'health', 'health', 'Whether the gateway and its providers are working', {
      route: 'GET /api/v1/health/ready'
    }),
    item('Audit log', 'audit', 'audit', 'Who changed what, and when', { route: 'GET /api/v1/audit' })
  ]
};
