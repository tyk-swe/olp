import { formatInteger } from '#lib/format.js';
import type { Traffic } from './api.js';

const hour = 60 * 60 * 1000;
const clock = new Intl.DateTimeFormat('en-US', { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' });

export function hourlyTraffic({ period, points }: Traffic) {
  const start = Date.parse(period.filters.start);
  const end = Date.parse(period.filters.end);
  const first = Math.floor(start / hour) * hour;
  const counts = new Map(points.map((point) => [Date.parse(point.bucket), point.request_count]));
  const slots = Array.from({ length: Math.ceil((end - first) / hour) }, (_, index) => {
    const time = first + index * hour;
    const from = clock.format(Math.max(time, start));
    const to = clock.format(Math.min(time + hour, end));
    const count = counts.get(time);
    const requests =
      count === undefined ? 'No records' : `${formatInteger(count)} ${count === 1 ? 'request' : 'requests'}`;
    return { time, from, to, count, label: `${from} – ${to} · ${requests}` };
  });
  const peak = Math.max(1, ...counts.values());
  const unit = 10 ** Math.floor(Math.log10(peak));
  const ceiling = Math.ceil(peak / unit) * unit;
  return { slots, ceiling };
}
