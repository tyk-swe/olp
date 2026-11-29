import { describe, expect, it } from 'vitest';
import { applyBrand } from './brand';

function styleSheet() {
  const values = new Map<string, string>();
  return {
    values,
    setProperty: (name: string, value: string | null) =>
      void values.set(name, value ?? ''),
    removeProperty: (name: string) => {
      values.delete(name);
      return '';
    }
  };
}

const scale = {
  300: '#9fc9c4',
  400: '#4f9d95',
  500: '#0f766e',
  600: '#0d645e',
  700: '#0a534d'
};

describe('installation brand color', () => {
  it('fills with the exact brand color and lifts it on dark surfaces', () => {
    const style = styleSheet();

    applyBrand(style, scale);

    expect(Object.fromEntries(style.values)).toEqual({
      '--brand-fill': scale[500],
      '--brand-fill-hover': scale[600],
      '--brand-on-dark': scale[400],
      '--brand-foreground': '#ffffff'
    });
  });

  it('returns to the monochrome theme when the brand color is removed', () => {
    const style = styleSheet();
    applyBrand(style, scale);

    applyBrand(style, null);

    expect(style.values.size).toBe(0);
  });
});
