import type { Attachment } from './api';

export const scopeLabels: Record<Attachment['scope'], string> = {
  installation: 'Installation',
  organization: 'Organization',
  project: 'Project',
  route: 'Route',
  toolset: 'Toolset',
  'api-key': 'API key'
};
