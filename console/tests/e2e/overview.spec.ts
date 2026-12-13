import { expect, test } from './journey';

test.use({ hasTouch: true, viewport: { width: 340, height: 800 } });

test('a tap near the start of the second hour shows the same traffic as keyboard inspection', async ({ page }) => {
  await page.goto('/');
  const chart = page.getByRole('slider', { name: 'Inspect hourly requests' });
  await chart.press('Home');
  await chart.press('ArrowRight');
  const secondHour = await chart.getAttribute('aria-valuetext');
  await chart.press('Escape');
  await expect(chart).toHaveAttribute('aria-valuetext', 'No hour selected');

  const bounds = (await chart.boundingBox())!;
  const hours = Number(await chart.getAttribute('max')) + 1;
  await page.touchscreen.tap(bounds.x + (1.2 * bounds.width) / hours, bounds.y + bounds.height / 2);
  await expect(chart).toHaveAttribute('aria-valuetext', secondHour!);
});
