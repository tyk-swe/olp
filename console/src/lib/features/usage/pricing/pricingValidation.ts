import { isDecimal } from '#lib/editing/formats.js';
import { formProblem, normalizeDecimal, wholeNumber, type Validation } from '#lib/editing/validation.js';
import type { components } from '#lib/management/schema.js';

export function optionalDecimal(value: string): Validation<string | null, never> {
  const decimal = normalizeDecimal(value);
  if (!decimal) return { ok: true, value: null };
  if (!isDecimal(decimal)) return formProblem('Enter a non-negative decimal number.');
  return { ok: true, value: decimal };
}

export function parseEffectiveIso(raw: string): Validation<string, never> {
  const date = new Date(raw);
  if (Number.isNaN(date.getTime())) return formProblem('Enter a valid effective date and time.');
  return { ok: true, value: date.toISOString() };
}

const toolNamePattern = /^[a-z][a-z0-9_]{0,63}$/;

export function toolNameText(value: string): Validation<string, never> {
  const name = value.trim();
  if (!toolNamePattern.test(name)) {
    return formProblem('Tool names are lowercase letters, digits and underscores, starting with a letter.');
  }
  return { ok: true, value: name };
}

export function toolFeeRows(rows: { name: string; fee: string }[]): Validation<Record<string, string> | null, never> {
  const calls: Record<string, string> = {};
  for (const row of rows) {
    if (!row.name.trim()) {
      if (row.fee.trim()) return formProblem('Enter a tool name for every tool fee.');
      continue;
    }
    const name = toolNameText(row.name);
    if (!name.ok) return name;
    if (Object.hasOwn(calls, name.value)) return formProblem(`Tool ${name.value} is listed twice.`);
    const fee = optionalDecimal(row.fee);
    if (!fee.ok) return fee;
    if (!fee.value) return formProblem(`Enter a fee for tool ${name.value}.`);
    calls[name.value] = fee.value;
  }
  const count = Object.keys(calls).length;
  if (count === 0) return { ok: true, value: null };
  if (count > 16) return formProblem('At most 16 tool fees per price.');
  return { ok: true, value: calls };
}

export function tierRows(
  rows: { threshold: string; rates: Record<string, string> }[],
  entryFields: readonly string[]
): Validation<components['schemas']['PriceTier'][] | null, never> {
  if (rows.length === 0) return { ok: true, value: null };
  if (rows.length > 8) return formProblem('At most 8 tiers per price.');
  if (entryFields.length === 0) {
    return formProblem('Tiers replace the per-million rates; enter a rate first.');
  }

  const tiers: components['schemas']['PriceTier'][] = [];
  for (const [index, row] of rows.entries()) {
    const threshold = row.threshold.trim();
    const invalid = `Tier ${index + 1} needs a positive token threshold.`;
    const error = wholeNumber(
      threshold,
      {},
      { invalid, outOfRange: `Tier ${index + 1} needs a token threshold no greater than ${Number.MAX_SAFE_INTEGER}.` }
    );
    if (error) return formProblem(error);
    const above = Number(threshold);
    if (!above) return formProblem(invalid);
    if (index > 0 && above <= tiers[index - 1].above_input_tokens)
      return formProblem('Tier thresholds must be strictly increasing.');
    const rates: Record<string, string> = {};
    for (const field of entryFields) {
      const parsed = optionalDecimal(row.rates[field] ?? '');
      if (!parsed.ok) return parsed;
      if (!parsed.value) {
        return formProblem(`Tier ${index + 1} needs a ${field.replaceAll('_', ' ')} rate.`);
      }
      rates[field] = parsed.value;
    }
    tiers.push({ above_input_tokens: above, ...rates } as components['schemas']['PriceTier']);
  }
  return { ok: true, value: tiers };
}

const dayTime = /^([01]?\d|2[0-3]):([0-5]\d)$/;

function windowTime(value: string, label: string): Validation<string, never> {
  const time = value.trim();
  if (time === '24:00') return { ok: true, value: time };
  const match = dayTime.exec(time);
  if (!match) return formProblem(`${label} is a HH:MM time.`);
  return { ok: true, value: `${match[1].padStart(2, '0')}:${match[2]}` };
}

function validTimeZone(timeZone: string): boolean {
  try {
    new Intl.DateTimeFormat('en', { timeZone });
    return true;
  } catch {
    return false;
  }
}

export function windowsDraft(
  zone: string,
  periods: { days: number[]; start: string; end: string; multiplier: string }[]
): Validation<components['schemas']['PriceWindows'] | null, never> {
  const kept = periods.filter(
    (period) => period.days.length > 0 || period.start.trim() || period.end.trim() || period.multiplier.trim()
  );
  if (!zone.trim() && kept.length === 0) return { ok: true, value: null };
  const timeZone = zone.trim();
  if (!timeZone) return formProblem('Enter an IANA time zone for the windows.');
  if (!validTimeZone(timeZone)) return formProblem(`Unknown IANA time zone ${timeZone}.`);
  if (kept.length === 0) return formProblem('Add at least one window period.');
  if (kept.length > 32) return formProblem('At most 32 window periods.');
  const validatedPeriods: components['schemas']['PriceWindows']['periods'] = [];
  for (const [index, period] of kept.entries()) {
    if (period.days.length === 0) return formProblem(`Window ${index + 1} needs at least one day.`);
    const start = windowTime(period.start, `Window ${index + 1} start`);
    if (!start.ok) return start;
    if (start.value === '24:00') return formProblem(`Window ${index + 1} starts before 24:00.`);
    const end = windowTime(period.end, `Window ${index + 1} end`);
    if (!end.ok) return end;
    if (end.value !== '24:00' && end.value <= start.value)
      return formProblem(`Window ${index + 1} ends after it starts.`);
    const multiplier = optionalDecimal(period.multiplier);
    if (!multiplier.ok) return multiplier;
    if (!multiplier.value) return formProblem(`Window ${index + 1} needs a multiplier.`);
    validatedPeriods.push({
      days: [...period.days].sort((a, b) => a - b),
      start: start.value,
      end: end.value,
      multiplier: multiplier.value
    });
  }
  return { ok: true, value: { time_zone: timeZone, periods: validatedPeriods } };
}
