import { expect, test } from './journey';

test('request filter status strip inputs stack full-width on mobile and stay right-aligned on desktop', async ({
  page
}) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto('/requests');

  const form = page.getByRole('form', { name: 'Request filters' });
  await expect(form).toBeVisible();

  const statusCode = form.locator('input[name="status"]');
  const idLookup = form.locator('input[name="id_lookup"]');
  const sessionId = form.locator('input[name="session"]');
  const model = form.locator('input[name="model"]');

  await expect(statusCode).toBeVisible();
  await expect(idLookup).toBeVisible();
  await expect(sessionId).toBeVisible();
  await expect(model).toBeVisible();

  const [statusBox, idBox, sessionBox, modelBox] = await Promise.all([
    statusCode.boundingBox(),
    idLookup.boundingBox(),
    sessionId.boundingBox(),
    model.boundingBox()
  ]);
  expect(statusBox).not.toBeNull();
  expect(idBox).not.toBeNull();
  expect(sessionBox).not.toBeNull();
  expect(modelBox).not.toBeNull();

  // At 390x844, all three status strip inputs share the same left edge and full width as .request-fields.
  for (const box of [statusBox!, idBox!, sessionBox!]) {
    expect(Math.abs(box.x - modelBox!.x)).toBeLessThanOrEqual(1);
    expect(Math.abs(box.width - modelBox!.width)).toBeLessThanOrEqual(1);
  }
  expect(statusBox!.y).toBeLessThan(idBox!.y);
  expect(idBox!.y).toBeLessThan(sessionBox!.y);

  const mobileOverflow = await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth);
  expect(mobileOverflow).toBe(false);

  // At desktop width (>= 52rem container), status strip inputs stay right-aligned on one row beside Status presets.
  await page.setViewportSize({ width: 1280, height: 800 });

  const presets = form.locator('.status-presets');
  const stripInputs = form.locator('.status-strip-inputs');
  await expect(presets).toBeVisible();
  await expect(stripInputs).toBeVisible();

  const [presetsBox, stripInputsBox, desktopStatusBox, desktopIdBox, desktopSessionBox] = await Promise.all([
    presets.boundingBox(),
    stripInputs.boundingBox(),
    statusCode.boundingBox(),
    idLookup.boundingBox(),
    sessionId.boundingBox()
  ]);
  expect(presetsBox).not.toBeNull();
  expect(stripInputsBox).not.toBeNull();
  expect(desktopStatusBox).not.toBeNull();
  expect(desktopIdBox).not.toBeNull();
  expect(desktopSessionBox).not.toBeNull();

  // Presets and inputs sit on the same row, with all three inputs aligned horizontally and right-aligned.
  expect(stripInputsBox!.x).toBeGreaterThanOrEqual(presetsBox!.x + presetsBox!.width - 1);
  expect(Math.abs(desktopStatusBox!.y - desktopIdBox!.y)).toBeLessThanOrEqual(2);
  expect(Math.abs(desktopIdBox!.y - desktopSessionBox!.y)).toBeLessThanOrEqual(2);
  expect(desktopStatusBox!.x).toBeLessThan(desktopIdBox!.x);
  expect(desktopIdBox!.x).toBeLessThan(desktopSessionBox!.x);
  expect(
    Math.abs(desktopSessionBox!.x + desktopSessionBox!.width - (stripInputsBox!.x + stripInputsBox!.width))
  ).toBeLessThanOrEqual(2);
});
