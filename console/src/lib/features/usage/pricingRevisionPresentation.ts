import type { PricingRevision } from './pricing';

export function extraComponents(
  price: PricingRevision['prices'][number]
): string {
  const parts: string[] = [];
  for (const [key, label] of [
    ['audio_input_per_million', 'audio in'],
    ['cached_audio_input_per_million', 'cached audio'],
    ['audio_output_per_million', 'audio out'],
    ['image_input_per_million', 'image in'],
    ['cached_image_input_per_million', 'cached image'],
    ['image_output_per_million', 'image out'],
    ['training_per_million', 'training / million'],
    ['storage_per_gib_day', 'storage / GiB-day'],
    [
      'cache_storage_per_million_token_hour',
      'cache storage / million token-hours'
    ],
    ['per_request', 'per request'],
    ['batch_multiplier', 'batch']
  ] as const) {
    if ((price as Record<string, unknown>)[key] != null)
      parts.push(`${label} ${(price as Record<string, unknown>)[key]}`);
  }
  if (price.tool_calls && Object.keys(price.tool_calls).length)
    parts.push(`tools ${Object.keys(price.tool_calls).join(', ')}`);
  if (price.container_per_session)
    for (const [tier, fee] of Object.entries(price.container_per_session))
      parts.push(`container ${tier} / session ${fee}`);
  if (price.tiers?.length) parts.push(`${price.tiers.length} tiers`);
  if (price.windows?.time_zone)
    parts.push(`windows ${price.windows.time_zone}`);
  return parts.join(' · ');
}
