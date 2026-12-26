export function sessionFilterProblem(
  session_id?: string,
  attribution_key?: string,
  attribution_value?: string
): string | null {
  if (session_id && attribution_key === 'session' && attribution_value && attribution_value !== session_id)
    return 'The session filter conflicts with the attribution value.';
  if (attribution_value && !attribution_key) return 'An attribution value needs its attribution key.';
  return null;
}
