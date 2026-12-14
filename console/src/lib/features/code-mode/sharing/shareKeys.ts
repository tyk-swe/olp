import { codeKeys } from '../api.js';

export const shareKeys = {
  shares: (principal: string, project: string) => [...codeKeys.root, 'shares', principal, project] as const
};
