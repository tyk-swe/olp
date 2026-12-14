export function sessionFilterProblem(
  session_id?: string,
  attribution_key?: string,
  attribution_value?: string
): string | null {
  if (session_id && attribution_key && attribution_key !== 'session')
    return 'The session filter conflicts with the attribution key.';
  if (session_id && attribution_value && attribution_value !== session_id)
    return 'The session filter conflicts with the attribution value.';
  if (attribution_value && !attribution_key && !session_id) return 'An attribution value needs its attribution key.';
  return null;
}
