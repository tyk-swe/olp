import { ERROR_CLASS_LABELS } from '#lib/copy/glossary.js';

const LOCALE = 'en-US';

const dateTimeFormat = new Intl.DateTimeFormat(LOCALE, { dateStyle: 'medium', timeStyle: 'long' });
// Daily buckets are UTC midnights; formatting locally shifts western time zones back a day.
const dayFormat = new Intl.DateTimeFormat(LOCALE, { dateStyle: 'medium', timeZone: 'UTC' });
const utcDateTimeFormat = new Intl.DateTimeFormat(LOCALE, {
  dateStyle: 'medium',
  timeStyle: 'medium',
  timeZone: 'UTC'
});
const timeFormat = new Intl.DateTimeFormat(LOCALE, { timeStyle: 'long' });
const timeZoneNameFormat = new Intl.DateTimeFormat(LOCALE, { timeZoneName: 'short' });
const compactFormat = new Intl.NumberFormat(LOCALE, { notation: 'compact', maximumFractionDigits: 1 });
const integerFormat = new Intl.NumberFormat(LOCALE, { maximumFractionDigits: 0 });
const signedPercentFormat = new Intl.NumberFormat(LOCALE, {
  style: 'percent',
  signDisplay: 'exceptZero',
  minimumFractionDigits: 1,
  maximumFractionDigits: 1
});
const percentFormat = new Intl.NumberFormat(LOCALE, {
  style: 'percent',
  minimumFractionDigits: 0,
  maximumFractionDigits: 1
});
const fixedFormats = [0, 1, 2].map(
  (digits) => new Intl.NumberFormat(LOCALE, { minimumFractionDigits: digits, maximumFractionDigits: digits })
);

export function formatDate(value?: string | null): string {
  if (!value) return '—';
  const date = new Date(value);
  if (Number.isNaN(date.valueOf())) return '—';
  return dateTimeFormat.format(date);
}

export function formatUTCDate(value: string): string {
  const date = new Date(value);
  if (Number.isNaN(date.valueOf())) return '—';
  return `${utcDateTimeFormat.format(date)} UTC`;
}

export function formatDay(value?: string | null): string {
  if (!value) return '—';
  const date = new Date(value);
  if (Number.isNaN(date.valueOf())) return '—';
  return dayFormat.format(date);
}

export function formatTime(value?: number | string | null): string {
  if (value === null || value === undefined || value === '') return '—';
  const date = new Date(value);
  if (Number.isNaN(date.valueOf())) return '—';
  return timeFormat.format(date);
}

export function dateTimeLocalValue(value: Date | string): string {
  const date = typeof value === 'string' ? new Date(value) : value;
  if (Number.isNaN(date.valueOf())) return '';
  const local = new Date(date.valueOf() - date.getTimezoneOffset() * 60_000);
  return local.toISOString().slice(0, 16);
}

export function localTimeZoneName(date: Date = new Date()): string {
  return (
    timeZoneNameFormat.formatToParts(date).find((part) => part.type === 'timeZoneName')?.value ??
    Intl.DateTimeFormat().resolvedOptions().timeZone
  );
}

export function formatCompact(value: number | string | null | undefined): string {
  if (value === null || value === undefined || value === '') return '—';
  const number = typeof value === 'number' ? value : Number(value);
  if (!Number.isFinite(number)) return String(value);
  return compactFormat.format(number);
}

export function formatSignedPercent(ratio: number | null | undefined): string {
  if (ratio === null || ratio === undefined || !Number.isFinite(ratio)) return '—';
  return signedPercentFormat.format(ratio);
}

export function formatPercent(ratio: number | null | undefined): string {
  if (ratio === null || ratio === undefined || !Number.isFinite(ratio)) return '—';
  return percentFormat.format(ratio);
}

export function formatLatency(ms: number | null | undefined): string {
  if (ms === null || ms === undefined || !Number.isFinite(ms)) return '—';
  if (ms >= 1000) {
    const seconds = ms / 1000;
    const digits = seconds >= 10 ? 1 : 2;
    return `${fixedFormats[digits].format(seconds)} s`;
  }
  return `${integerFormat.format(Math.round(ms))} ms`;
}

export function formatOutputTps(tps: number | null | undefined): string {
  if (tps === null || tps === undefined || !Number.isFinite(tps) || tps <= 0) return '—';
  const digits = tps >= 100 ? 0 : 1;
  return `${fixedFormats[digits].format(tps)} tok/s`;
}

export function formatInteger(value: number | string | null | undefined): string {
  if (value === null || value === undefined || value === '') return '—';
  const number = typeof value === 'number' ? value : Number(value);
  if (!Number.isFinite(number)) return String(value);
  return integerFormat.format(number);
}

const costFormats = new Map<string, Intl.NumberFormat>();

function costFormat(currency: string | null | undefined, subCent: boolean): Intl.NumberFormat {
  const key = `${currency ?? ''}|${subCent}`;
  const existing = costFormats.get(key);
  if (existing) return existing;
  const fractionDigits = { minimumFractionDigits: subCent ? 4 : 2, maximumFractionDigits: subCent ? 6 : 2 };
  const format = new Intl.NumberFormat(
    LOCALE,
    currency ? { style: 'currency', currency, ...fractionDigits } : fractionDigits
  );
  costFormats.set(key, format);
  return format;
}

export function formatCost(value?: string | null, currency?: string | null): string {
  if (value === null || value === undefined || value === '') return 'Unpriced';
  const number = Number(value);
  if (!Number.isFinite(number)) return currency ? `${value} ${currency}` : String(value);
  if (number > 0 && number < 0.000001) return `<${costFormat(currency, true).format(0.000001)}`;
  if (Math.abs(number) > Number.MAX_SAFE_INTEGER) return formatBudget(value, currency);
  return costFormat(currency, number < 0.01).format(number);
}

export function formatBudget(value?: string | null, currency?: string | null): string {
  if (value === null || value === undefined || value === '') return '—';
  const parsed = /^(\d+)(?:\.(\d+))?$/.exec(value.trim());
  if (!parsed) return currency ? `${value} ${currency}` : value;
  const integer = parsed[1].replace(/^0+(?=\d)/, '');
  const fraction = (parsed[2] ?? '').replace(/0+$/, '');
  const subCent = integer === '0' && fraction.slice(0, 2).padEnd(2, '0') === '00';
  const exactFraction = fraction.padEnd(subCent ? 4 : 2, '0');
  return costFormat(currency, subCent)
    .formatToParts(BigInt(integer))
    .map((part) => (part.type === 'fraction' ? exactFraction : part.value))
    .join('');
}

export function statusTone(status?: number | null, errorClass?: string | null) {
  if (errorClass || (status !== null && status !== undefined && status >= 500)) return 'danger';
  if (status !== null && status !== undefined && status >= 400) return 'warning';
  if (status !== null && status !== undefined && status >= 200 && status < 400) return 'success';
  return '';
}

export function statusLabel(status?: number | null, errorClass?: string | null): string {
  if (errorClass) return errorClass;
  if (status === null || status === undefined) return 'In progress';
  return String(status);
}

export function stateLabel(value?: string | null): string {
  return value ? value.replaceAll('_', ' ') : 'unknown';
}

export function stateTitle(value?: string | null): string {
  const label = stateLabel(value);
  return `${label.charAt(0).toUpperCase()}${label.slice(1)}`;
}

export function formatErrorClass(value?: string | null): string {
  if (!value) return stateTitle(value);
  const trimmed = value.trim();
  if (!trimmed) return stateTitle(null);
  return ERROR_CLASS_LABELS[trimmed as keyof typeof ERROR_CLASS_LABELS] ?? stateTitle(trimmed);
}

const BYTE_UNITS = ['B', 'KiB', 'MiB', 'GiB', 'TiB', 'PiB'];

export function formatBytes(value?: number | string | null): string {
  if (value === null || value === undefined || value === '') return '—';
  const number = typeof value === 'number' ? value : Number(value);
  if (!Number.isFinite(number)) return '—';
  const sign = number < 0 ? '-' : '';
  let size = Math.abs(number);
  let unit = 0;
  while (size >= 1024 && unit < BYTE_UNITS.length - 1) {
    size /= 1024;
    unit += 1;
  }
  const digits = unit === 0 || size >= 100 ? 0 : size >= 10 ? 1 : 2;
  return `${sign}${fixedFormats[digits].format(size)} ${BYTE_UNITS[unit]}`;
}

export function shortDigest(digest: string): string {
  return digest.slice(0, 12);
}
