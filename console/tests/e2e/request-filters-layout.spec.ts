import { expect, test } from './journey';

test('request filter status strip inputs span full width on mobile and stay right-aligned on desktop', async ({
  page
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto('/requests');

  const form = page.locator('form[aria-label="Request filters"]');
  await expect(form).toBeVisible();

  const statusStrip = form.locator('.status-strip');
  const statusPresets = form.locator('.status-presets');
  const statusCode = form.locator('.status-code-field input[name="status"]');
  const idLookup = form.locator('.id-lookup-field input[name="id_lookup"]');
  const sessionId = form.locator('.session-id-field input[name="session"]');
  const modelField = form.locator('.request-fields input[name="model"]');

  await expect(statusCode).toBeVisible();
  await expect(idLookup).toBeVisible();
  await expect(sessionId).toBeVisible();
  await expect(modelField).toBeVisible();

  // Mobile (390x844): all three status strip inputs stack full-width, aligned flush left with .request-fields.
  const mobileStatusCode = await statusCode.boundingBox();
  const mobileIdLookup = await idLookup.boundingBox();
  const mobileSessionId = await sessionId.boundingBox();
  const mobileModel = await modelField.boundingBox();

  expect(mobileStatusCode).not.toBeNull();
  expect(mobileIdLookup).not.toBeNull();
  expect(mobileSessionId).not.toBeNull();
  expect(mobileModel).not.toBeNull();

  for (const box of [mobileStatusCode!, mobileIdLookup!, mobileSessionId!]) {
    expect(Math.abs(box.x - mobileModel!.x)).toBeLessThanOrEqual(1);
    expect(Math.abs(box.width - mobileModel!.width)).toBeLessThanOrEqual(1);
  }
  expect(mobileStatusCode!.y).toBeLessThan(mobileIdLookup!.y);
  expect(mobileIdLookup!.y).toBeLessThan(mobileSessionId!.y);

  // Filling Status code and a valid trace ID (revealing Open trace) keeps field sizing stable without overflow.
  await statusCode.fill('429');
  await idLookup.fill('0123456789abcdef0123456789abcdef');
  await expect(form.getByRole('link', { name: 'Open trace' })).toBeVisible();

  const mobileStatusCodeFilled = await statusCode.boundingBox();
  const mobileIdLookupFilled = await idLookup.boundingBox();
  expect(Math.abs(mobileStatusCodeFilled!.width - mobileModel!.width)).toBeLessThanOrEqual(1);
  expect(Math.abs(mobileIdLookupFilled!.width - mobileModel!.width)).toBeLessThanOrEqual(1);

  const mobileOverflow = await form.evaluate((el) => ({
    formHorizontalOverflow: el.scrollWidth > el.clientWidth,
    documentHorizontalOverflow: document.documentElement.scrollWidth > window.innerWidth
  }));
  expect(mobileOverflow.formHorizontalOverflow).toBe(false);
  expect(mobileOverflow.documentHorizontalOverflow).toBe(false);

  // Desktop (>= 52rem container): inputs stay right-aligned on one row beside Status presets.
  await page.setViewportSize({ width: 1280, height: 800 });

  const desktopStrip = await statusStrip.boundingBox();
  const desktopPresets = await statusPresets.boundingBox();
  const desktopStatusCode = await statusCode.boundingBox();
  const desktopIdLookup = await idLookup.boundingBox();
  const desktopSessionId = await sessionId.boundingBox();

  expect(desktopStrip).not.toBeNull();
  expect(desktopPresets).not.toBeNull();
  expect(desktopStatusCode).not.toBeNull();
  expect(desktopIdLookup).not.toBeNull();
  expect(desktopSessionId).not.toBeNull();

  expect(desktopStatusCode!.x).toBeGreaterThanOrEqual(desktopPresets!.x + desktopPresets!.width);
  expect(Math.abs(desktopStatusCode!.y - desktopIdLookup!.y)).toBeLessThanOrEqual(2);
  expect(Math.abs(desktopIdLookup!.y - desktopSessionId!.y)).toBeLessThanOrEqual(2);
  expect(
    Math.abs(desktopSessionId!.x + desktopSessionId!.width - (desktopStrip!.x + desktopStrip!.width))
  ).toBeLessThanOrEqual(2);
  expect(desktopStatusCode!.width).toBeLessThan(desktopIdLookup!.width);
});
