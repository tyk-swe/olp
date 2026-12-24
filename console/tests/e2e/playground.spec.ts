import { askPlayground, expect, test } from './journey';

for (const streamed of [false, true]) {
  test(`the playground shows the ${streamed ? 'streamed' : 'unary'} answer and what it cost in tokens`, async ({
    page,
    vendor
  }) => {
    const result = await askPlayground(page, streamed);

    await expect(result.getByRole('heading', { name: 'Text', exact: true })).toBeVisible();
    await expect(result).toContainText(vendor.answer);
    const total = result.getByText('Total tokens', { exact: true }).locator('..').getByRole('definition');
    await expect(total).toHaveText(String(vendor.inputTokens + vendor.outputTokens));

    if (streamed) {
      await result.getByRole('checkbox', { name: 'Raw frames' }).check();
      await expect(result.getByRole('heading', { name: 'Frames', exact: true })).toBeVisible();
    }
  });
}
