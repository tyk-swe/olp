export function isDecimal(value: string): boolean {
  return /^\d+(?:\.\d+)?$/.test(value);
}

export function isAmount(value: string): boolean {
  return /^\d{1,12}(?:\.\d{1,12})?$/.test(value);
}

export function isPositiveAmount(value: string): boolean {
  return isAmount(value) && /[1-9]/.test(value);
}
