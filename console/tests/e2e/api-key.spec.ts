import { expect, route, test } from './journey';

test('a new API key serves the published route and its usage is reported', async ({
  page,
  playwright,
  baseURL,
  vendor
}) => {
  const name = 'browser-key';
  const expiryA = '2099-01-01T12:00';
  await page.goto('/keys/new');
  await page.getByRole('textbox', { name: 'Key name' }).fill(name);
  await page.getByLabel('Expires at (optional)', { exact: true }).fill(expiryA);
  await page.getByRole('button', { name: 'Create and show key' }).click();
  await expect(page.getByText('Select routes or groups, or explicitly allow all routes.')).toBeVisible();
  const routesPicker = page.getByRole('combobox', { name: 'Routes', exact: true });
  await routesPicker.fill(route);
  await page.getByRole('option', { name: new RegExp(`^${route}`) }).click();
  const desktop = page.viewportSize()!;
  await page.setViewportSize({ width: 390, height: 844 });
  await page.getByRole('button', { name: 'Create and show key' }).click();
  const issued = page.getByRole('dialog', { name: 'Copy this secret now.' });
  await expect(issued.locator('code').first()).toBeInViewport();
  await page.setViewportSize(desktop);
  const secret = (await issued.locator('code').first().innerText()).trim();

  const client = await playwright.request.newContext({ baseURL });
  await expect(async () => {
    const models = await client.get('/v1/models', { headers: { authorization: `Bearer ${secret}` } });
    expect((await models.json()).data.map((model: { id: string }) => model.id)).toEqual([route]);
    const answer = await client.post('/v1/chat/completions', {
      headers: { authorization: `Bearer ${secret}` },
      data: { model: route, messages: [{ role: 'user', content: 'hello' }] }
    });
    expect(answer.status()).toBe(200);
    expect((await answer.json()).choices[0].message.content).toBe(vendor.answer);
  }).toPass();
  await client.dispose();

  await issued.getByRole('button', { name: 'I have saved the key' }).click();
  const usageLink = page.getByRole('link', { name: `Usage for ${name}` });
  const keyID = new URL((await usageLink.getAttribute('href'))!, baseURL).searchParams.get('api_key_id')!;
  await usageLink.click();
  const metric = (label: string) =>
    page
      .getByRole('region', { name: 'Usage summary' })
      .getByRole('article')
      .filter({ has: page.getByText(label, { exact: true }) })
      .locator('strong');
  const refresh = page.getByRole('button', { name: 'Refresh' });
  await expect(async () => {
    await refresh.click();
    await expect(refresh).toBeEnabled();
    expect(await metric('Input / output tokens').innerText()).toBe(`${vendor.inputTokens} / ${vendor.outputTokens}`);
  }).toPass();
  await expect(metric('Requests')).toHaveText('1');

  const range = await page.evaluate(() => {
    const now = Date.now();
    return [48, 1].map((hours) => {
      const date = new Date(now - hours * 60 * 60 * 1000);
      const local = new Date(date.valueOf() - date.getTimezoneOffset() * 60_000).toISOString().slice(0, 16);
      return { local, iso: new Date(local).toISOString() };
    });
  });
  const [from, to] = range;
  await page.getByLabel('From', { exact: true }).fill(from.local);
  await page.getByLabel('To', { exact: true }).fill(to.local);
  await page.getByRole('form', { name: 'Usage filters' }).getByRole('button', { name: 'Apply' }).click();
  await expect(page).toHaveURL(
    (url) => url.searchParams.get('start') === from.iso && url.searchParams.get('end') === to.iso
  );

  await page.getByLabel('From', { exact: true }).fill('');
  await page.getByRole('button', { name: 'Last 7d' }).click();
  await expect(page).toHaveURL((url) => {
    const start = Date.parse(url.searchParams.get('start') ?? '');
    const end = Date.parse(url.searchParams.get('end') ?? '');
    const days = (end - start) / (24 * 60 * 60 * 1000);
    return url.searchParams.get('granularity') === 'day' && Math.round(days) === 7;
  });

  await page.goto('/requests');
  const filters = page.getByRole('form', { name: 'Request filters' });
  await filters.getByLabel('Status code').fill('200');
  await filters.getByText('More filters', { exact: true }).click();
  const keyFilter = filters.getByRole('combobox', { name: 'API key', exact: true });
  await expect(keyFilter).not.toHaveAttribute('aria-busy', 'true');
  await keyFilter.fill(name);
  await filters.getByRole('option', { name: new RegExp(name) }).click();
  await filters.getByRole('button', { name: 'Apply' }).click();
  const filtered = (url: URL) =>
    url.searchParams.get('api_key_id') === keyID && url.searchParams.get('status_code') === '200';
  await expect(page).toHaveURL(filtered);
  const request = page.getByRole('link', { name: /^View request / });
  await expect(request).toHaveCount(1);
  await request.click();
  await expect(page.getByRole('region', { name: 'Request summary' }).getByText('200', { exact: true })).toBeVisible();
  const decision = page.getByRole('region', { name: 'Route decision' });
  await expect(decision.getByText(route, { exact: true })).toBeVisible();
  await expect(decision.getByText(keyID, { exact: true })).toBeVisible();
  await expect(decision).toContainText(new RegExp(`Input tokens\\s*${vendor.inputTokens}(?!\\d)`));
  await expect(decision).toContainText(new RegExp(`Output tokens\\s*${vendor.outputTokens}(?!\\d)`));
  await page.getByRole('link', { name: 'All requests' }).click();
  await expect(page).toHaveURL(filtered);
  await expect(keyFilter).toHaveValue(name);
  await expect(request).toHaveCount(1);

  await page.goto(`/keys/${keyID}`);
  await page.getByRole('textbox', { name: 'Key name' }).fill(`${name}-saved`);
  const confirmations: string[] = [];
  page.on('dialog', async (dialog) => {
    confirmations.push(dialog.message());
    await dialog.dismiss();
  });
  const saved = page.waitForResponse(
    (response) => response.url().endsWith(`/api/v1/api-keys/${keyID}`) && response.request().method() === 'PATCH'
  );
  await page.getByRole('button', { name: 'Save and publish', exact: true }).click();
  expect((await saved).status()).toBe(200);
  await expect(page).toHaveURL(/\/keys$/);
  expect(confirmations).toEqual([]);
});
