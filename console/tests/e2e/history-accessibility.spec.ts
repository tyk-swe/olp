import { expect, test } from './journey';

test('keyboard users can tab to and scroll long captured messages', async ({ page }) => {
  const id = '00000000-0000-4000-8000-000000000001';
  await page.route(`**/api/v1/requests/${id}`, (route) =>
    route.fulfill({
      json: {
        id,
        route: 'browser-route',
        operation: 'generation',
        surface: 'openai',
        runtime_generation_id: 'gen-1',
        started_at: '2026-12-24T00:00:00Z',
        payload_captured: true,
        local_payload_available: true,
        attempts: [],
        feedback: []
      }
    })
  );
  await page.route(`**/api/v1/requests/${id}/payload`, (route) =>
    route.fulfill({
      json: {
        request_id: id,
        input: { messages: [{ role: 'user', content: 'Captured line\n'.repeat(150) }] },
        byte_size: 2100,
        captured_at: '2026-12-24T00:00:01Z',
        expires_at: '2026-12-25T00:00:00Z'
      }
    })
  );
  await page.goto(`/requests/${id}`);
  await page.getByRole('button', { name: 'Load captured payload' }).click({ timeout: 10000 });
  const message = page.getByRole('region', { name: 'user message 1' });
  await expect(message).toBeVisible();
  await page.locator('.message-head button').first().focus();
  await page.keyboard.press('Tab');
  await expect(message).toBeFocused();
  await page.keyboard.press('PageDown');
  await expect.poll(() => message.evaluate((element) => element.scrollTop)).toBeGreaterThan(0);
});

test('audit controls have room to click and nested diffs fit the viewport', async ({ page }) => {
  await page.route('**/api/v1/audit?*', (route) =>
    route.fulfill({
      json: {
        items: [
          {
            id: 'evt-1',
            occurred_at: '2026-12-24T01:00:00Z',
            actor_type: 'system',
            action: 'provider.update',
            resource_type: 'provider',
            resource_id: '00000000-0000-4000-8000-000000000010',
            outcome: 'success',
            before_value: { name: 'Old' },
            after_value: { name: 'New' }
          }
        ]
      }
    })
  );
  await page.goto('/audit');
  const resource = page.locator('.data-table > tbody > tr > td:nth-child(4)').first();
  for (const width of [1280, 320]) {
    await page.setViewportSize({ width, height: 800 });
    for (const selector of ['.truncated-trigger', 'a.entity-link']) {
      const control = resource.locator(selector);
      await expect(control).toBeVisible();
      const bounds = await control.boundingBox();
      expect(bounds?.width).toBeGreaterThanOrEqual(24);
      expect(bounds?.height).toBeGreaterThanOrEqual(24);
    }
    await page
      .getByRole('button', { name: /View diff/ })
      .first()
      .click({ timeout: 10000 });
    const table = page.getByRole('table', { name: 'Audit field changes' });
    await expect(table.getByRole('rowheader', { name: 'name' })).toBeVisible();
    expect(await table.evaluate((el) => el.scrollWidth <= el.clientWidth + 1)).toBe(true);
    expect(await table.locator('tbody th').evaluate((el) => getComputedStyle(el).position)).toBe('static');
    await page
      .getByRole('button', { name: /Hide diff/ })
      .first()
      .click({ timeout: 10000 });
  }
});
