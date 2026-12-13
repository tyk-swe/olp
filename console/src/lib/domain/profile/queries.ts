import { queryOptions } from '@tanstack/svelte-query';
import { getProfile, listOidcIdentities } from './api.js';
import { profileKeys } from './api.js';

export const profileQueries = {
  current: () => queryOptions({ queryKey: profileKeys.current(), queryFn: ({ signal }) => getProfile(signal) }),
  oidcIdentities: () =>
    queryOptions({ queryKey: profileKeys.oidcIdentities(), queryFn: ({ signal }) => listOidcIdentities(signal) })
};
