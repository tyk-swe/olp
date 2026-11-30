import { join } from 'node:path';
import {
  expect,
  test as base,
  type Locator,
  type Page
} from '@playwright/test';

export { expect };

function requireEnv(name: 'OLP_E2E_ORIGIN' | 'OLP_E2E_VENDOR'): string {
  const value = process.env[name]?.trim();
  if (!value) {
    throw new Error(
      `${name} is not set. Run browser E2E tests via \`make test-e2e-browser\`.`
    );
  }
  return value;
}

export const origin = requireEnv('OLP_E2E_ORIGIN');
const vendorOrigin = requireEnv('OLP_E2E_VENDOR');

export const session = join(
  import.meta.dirname,
  '../../test-results/session.json'
);

export const owner = {
  name: 'Olive Owner',
  email: 'owner@example.test',
  password: 'a long browser test password'
};

export const route = 'browser-route';

type Vendor = {
  endpoint: string;
  secret: string;
  model: string;
  answer: string;
  inputTokens: number;
  outputTokens: number;
};

export const test = base.extend<object, { vendor: Vendor }>({
  vendor: [
    async ({ playwright }, use) => {
      const api = await playwright.request.newContext();
      const scripted = await api.get(`${vendorOrigin}/fixture`);
      await use({ ...(await scripted.json()), endpoint: `${vendorOrigin}/v1` });
      await api.dispose();
    },
    { scope: 'worker' }
  ]
});

export async function askPlayground(
  page: Page,
  streamed: boolean
): Promise<Locator> {
  await page.goto('/playground');
  await expect(
    page.locator(`#playground-routes option[value="${route}"]`)
  ).toBeAttached();
  await page.getByRole('combobox', { name: 'Route slug' }).fill(route);
  await page.getByRole('textbox', { name: 'Prompt' }).fill('hello');
  await page
    .getByRole('checkbox', { name: 'Stream the response' })
    .setChecked(streamed);
  if (streamed) {
    await expect(
      page.getByText('Checking streaming eligibility…')
    ).toBeHidden();
  }
  await page.getByRole('button', { name: 'Run test' }).click();
  return page.getByRole('region', { name: 'Result' });
}
