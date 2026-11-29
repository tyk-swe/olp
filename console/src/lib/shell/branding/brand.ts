import type { Branding } from './api';

export function applyBrand(
  style: Pick<CSSStyleDeclaration, 'setProperty' | 'removeProperty'>,
  scale: Branding['accent_scale'] | undefined
) {
  const properties = {
    '--brand-fill': scale?.['500'],
    '--brand-fill-hover': scale?.['600'],
    '--brand-on-dark': scale?.['400'],
    '--brand-foreground': scale ? '#ffffff' : undefined
  };
  for (const [name, value] of Object.entries(properties))
    if (value) style.setProperty(name, value);
    else style.removeProperty(name);
}
