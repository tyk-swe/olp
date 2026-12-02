import type { Page } from '@playwright/test';
import { expect, owner, test } from './journey';

test.use({ storageState: { cookies: [], origins: [] } });

const lightCanvas = 'rgb(255, 255, 255)';

async function signIn(page: Page) {
  await page.getByLabel('Email').fill(owner.email);
  await page.getByLabel('Password', { exact: true }).fill(owner.password);
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
}

test('a signed-out visitor reaches the console only after signing in', async ({
  page
}) => {
  await page.goto('/keys');
  await expect(page).toHaveURL(/\/login/);

  await signIn(page);

  await expect(
    page.getByRole('heading', { name: 'API keys', exact: true })
  ).toBeVisible();
  await expect(page.getByRole('link', { name: owner.name })).toBeVisible();
});

test('browser Back returns to personal connections after authorization URL cleanup', async ({
  page
}) => {
  await page.goto('/agents/grants?code=fixture-code&state=fixture.signature');
  await signIn(page);
  await expect(page).toHaveURL('/agents/grants');
  await expect(
    page.getByRole('button', { name: 'Complete authorization' })
  ).toBeVisible();
  await page.getByRole('link', { name: 'API keys', exact: true }).click();
  await expect(
    page.getByRole('heading', { name: 'API keys', exact: true })
  ).toBeVisible();

  await page.goBack();

  await expect(page).toHaveURL('/agents/grants');
  await expect(
    page.getByRole('heading', { name: 'My connections', exact: true })
  ).toBeVisible();
});

test('a bookmark opens the destination overview behind its own login', async ({
  page
}) => {
  await page.goto('/keys');
  await signIn(page);
  await expect(
    page.getByRole('heading', { name: 'API keys', exact: true })
  ).toBeVisible();

  const current = new URL(page.url());
  const alternateHost =
    current.hostname === '127.0.0.1' ? 'localhost' : '127.0.0.1';
  const destination = new URL(
    `${current.protocol}//${alternateHost}${current.port ? `:${current.port}` : ''}`
  );
  const sidebar = page.getByRole('complementary');
  await sidebar.getByLabel(/Choose installation/).click();
  await sidebar.getByLabel('Bookmark name').fill('Destination');
  await sidebar.getByLabel('Installation origin').fill(destination.origin);
  await sidebar.getByRole('button', { name: 'Add bookmark' }).click();
  await sidebar
    .getByRole('combobox', { name: 'Switch installation' })
    .selectOption(destination.origin);

  await expect(page).toHaveURL(
    new URL('/login?return_to=%2F', destination).href
  );
  await expect(
    page.getByRole('button', { name: 'Sign in', exact: true })
  ).toBeVisible();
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

test('installation branding restyles the sign-in page for signed-out visitors', async ({
  page,
  browser
}) => {
  await page.goto('/settings/general');
  await signIn(page);
  const nameInput = page.getByLabel('Installation name');
  const colorInput = page.getByLabel('Brand color hex');
  const saveButton = page.getByRole('button', { name: 'Save identity' });
  await expect(nameInput).toBeEnabled();
  const originalName = await nameInput.inputValue();
  const originalColor = await colorInput.inputValue();

  try {
    await nameInput.fill('Harbor Proxy');
    await colorInput.fill('#0f766e');
    await saveButton.click();
    await expect(page.getByText('Installation branding saved.')).toBeVisible();
    await page.mouse.move(0, 0);
    await expect(saveButton).toHaveCSS('background-color', 'rgb(15, 118, 110)');

    const visitor = await browser.newPage({
      storageState: { cookies: [], origins: [] }
    });
    try {
      await visitor.goto('/login');
      await expect(
        visitor.getByText('Sign in to manage Harbor Proxy.')
      ).toBeVisible();
      await expect(visitor).toHaveTitle(/· Harbor Proxy$/);
      const signInButton = visitor.getByRole('button', {
        name: 'Sign in',
        exact: true
      });
      await expect(signInButton).toHaveCSS(
        'background-color',
        'rgb(15, 118, 110)'
      );
      await visitor.emulateMedia({ colorScheme: 'dark' });
      await expect(visitor.locator('body')).not.toHaveCSS(
        'background-color',
        lightCanvas
      );
      await expect(signInButton).toHaveCSS(
        'background-color',
        'rgb(15, 118, 110)'
      );
    } finally {
      await visitor.close();
    }
  } finally {
    await nameInput.fill(originalName);
    await colorInput.fill(originalColor);
    const restored = page.waitForResponse(
      (response) =>
        response.url().endsWith('/api/v1/branding') &&
        response.request().method() === 'PUT'
    );
    await saveButton.click();
    await restored;
  }
});
