import { expect, test } from './journey';

test('primary navigation drawer scrolls and remains operable at 400% zoom (320x256)', async ({ page }) => {
  await page.setViewportSize({ width: 320, height: 256 });
  await page.goto('/audit');
  await expect(page.getByRole('heading', { name: 'Audit log', exact: true })).toBeVisible();

  await page.getByRole('button', { name: 'Open navigation' }).click();

  const drawer = page.getByRole('dialog', { name: 'Navigation' });
  await expect(drawer).toBeVisible();

  const nav = drawer.getByRole('navigation', { name: 'Primary' });
  const navBox = await nav.boundingBox();
  expect(navBox).not.toBeNull();
  expect(navBox!.height).toBeGreaterThan(100);

  // Active link near the bottom of the primary nav should be revealed on open.
  const activeLink = nav.locator('a[aria-current="page"]');
  await expect(activeLink).toHaveText('Audit log');
  await expect(activeLink).toBeInViewport();
  const activeBox = await activeLink.boundingBox();
  expect(activeBox).not.toBeNull();
  expect(activeBox!.height).toBeGreaterThanOrEqual(24);

  // Close button should scroll with the top identity row rather than overlapping scrolled links.
  const closeButton = drawer.getByRole('button', { name: 'Close navigation' });
  const closeBoxWhileScrolled = await closeButton.boundingBox();
  expect(closeBoxWhileScrolled).not.toBeNull();
  expect(closeBoxWhileScrolled!.y + closeBoxWhileScrolled!.height).toBeLessThanOrEqual(activeBox!.y);

  // Primary nav links should have non-zero visible height and accept keyboard focus without horizontal overflow.
  const overviewLink = nav.getByRole('link', { name: 'Overview', exact: true });
  await overviewLink.focus();
  await expect(overviewLink).toBeFocused();
  await expect(overviewLink).toBeInViewport();
  const overviewBox = await overviewLink.boundingBox();
  expect(overviewBox).not.toBeNull();
  expect(overviewBox!.height).toBeGreaterThanOrEqual(24);

  // Verify keyboard navigation can reach a link further down the nav.
  const routesLink = nav.getByRole('link', { name: 'Routes', exact: true });
  await routesLink.focus();
  await expect(routesLink).toBeFocused();
  await expect(routesLink).toBeInViewport();

  const overflow = await drawer.evaluate((el) => ({
    drawerHorizontalOverflow: el.scrollWidth > el.clientWidth,
    documentHorizontalOverflow: document.documentElement.scrollWidth > window.innerWidth
  }));
  expect(overflow.drawerHorizontalOverflow).toBe(false);
  expect(overflow.documentHorizontalOverflow).toBe(false);
});
