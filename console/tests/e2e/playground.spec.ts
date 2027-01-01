import { askPlayground, expect, test } from './journey';

for (const streamed of [false, true]) {
  test(`the playground shows the ${streamed ? 'streamed' : 'unary'} answer and what it cost in tokens`, async ({
    page,
    vendor
  }) => {
    const result = await askPlayground(page, streamed);

    await expect(result.getByRole('heading', { name: 'Text', exact: true })).toBeVisible();
    await expect(result).toContainText(vendor.answer);
    await expect(result.getByTestId('result-metrics-bar')).toContainText(
      `Tokens ${vendor.inputTokens + vendor.outputTokens}`
    );

    if (streamed) {
      await result.getByRole('checkbox', { name: 'Raw frames' }).check();
      await expect(result.getByRole('heading', { name: 'Frames', exact: true })).toBeVisible();
    }
  });
}

test('keeps the sticky desktop composer clear of the topbar when scrolling long responses', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.goto('/playground');

  const topbar = page.locator('header.topbar');
  const composer = page.locator('.playground-grid > form.composer');
  const result = page.getByRole('region', { name: 'Result' });

  await expect(topbar).toBeVisible();
  await expect(composer).toBeVisible();
  await expect(result).toBeVisible();

  await result.evaluate((el: HTMLElement) => {
    el.style.minHeight = '2000px';
  });

  await page.evaluate(() => window.scrollTo(0, 600));
  await expect.poll(() => page.evaluate(() => window.scrollY)).toBeGreaterThan(200);

  const topbarBox = await topbar.boundingBox();
  const composerBox = await composer.boundingBox();
  expect(topbarBox).not.toBeNull();
  expect(composerBox).not.toBeNull();
  if (!topbarBox || !composerBox) throw new Error('Expected topbar and composer bounding boxes');

  expect(composerBox.y).toBeGreaterThanOrEqual(topbarBox.y + topbarBox.height + 23);
});
