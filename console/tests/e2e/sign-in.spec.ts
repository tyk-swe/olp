import type { Page } from '@playwright/test';
import { expect, owner, test } from './journey';

test.use({ storageState: { cookies: [], origins: [] } });

const lightCanvas = 'rgb(255, 255, 255)';

async function signIn(page: Page) {
  await page.getByLabel('Email').fill(owner.email);
  await page.getByLabel('Password', { exact: true }).fill(owner.password);
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
}

test('a signed-out visitor reaches the console only after signing in', async ({ page }) => {
  await page.goto('/keys');
  await expect(page).toHaveURL(/\/login/);

  await signIn(page);

  await expect(page.getByRole('heading', { name: 'API keys', exact: true })).toBeVisible();
  await expect(page.getByRole('link', { name: owner.name })).toBeVisible();
});

test('a signed-out theme choice survives a reload', async ({ page }) => {
  await page.goto('/login');
  const canvas = page.locator('body');
  await expect(canvas).toHaveCSS('background-color', lightCanvas);

  await page.getByTitle('Dark', { exact: true }).click();
  await expect(canvas).not.toHaveCSS('background-color', lightCanvas);

  await page.reload();
  await expect(page.getByRole('radio', { name: 'Dark' })).toBeChecked();
  await expect(canvas).not.toHaveCSS('background-color', lightCanvas);
});

test('form inputs scale with 200% root text zoom on narrow viewports while keeping a 16px floor', async ({ page }) => {
  await page.setViewportSize({ width: 640, height: 800 });
  await page.goto('/login');

  const email = page.getByLabel('Email');
  await expect(email).toHaveCSS('font-size', '16px');

  await page.addStyleTag({ content: 'html { font-size: 200%; }' });
  await expect(email).toHaveCSS('font-size', '32px');
});
