import { listAllCodePools, saveCodePool, type CodePool } from '../api.js';

export async function assignRouteKey(pool: CodePool, keyId: string, refresh: boolean) {
  const current = refresh ? (await listAllCodePools(pool.project_id)).find(({ id }) => id === pool.id) : pool;
  if (!current || current.api_key_ids.includes(keyId)) return current;
  const { project_id, name, kind, owner_user_id, account_ids, account_weights, api_key_ids } = current;
  return saveCodePool({
    kind: 'update',
    current,
    body: { project_id, name, kind, owner_user_id, account_ids, account_weights, api_key_ids: [...api_key_ids, keyId] }
  });
}
