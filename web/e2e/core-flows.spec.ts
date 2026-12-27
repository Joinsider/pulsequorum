// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 The Pulsequorum Authors

import { expect, test, type BrowserContext, type Page } from '@playwright/test';
import {
  ADMIN,
  CHANNEL_NAME,
  CHANNEL_URL,
  MONITOR_NAME,
  TARGET_URL,
  readSetupToken,
} from './support/state';

// The steps build on each other (admin, session, monitor, incident, channel),
// so they run in order inside one browser context.
test.describe.configure({ mode: 'serial' });

/** Navigation entries live in the sidenav; the dashboard has similarly named buttons. */
const navLink = (name: string) =>
  page.locator('#app-navigation').getByRole('link', { name, exact: true });

let context: BrowserContext;
let page: Page;

test.beforeAll(async ({ browser }) => {
  context = await browser.newContext();
  page = await context.newPage();
});

test.afterAll(async () => {
  await context.close();
});

test('setup creates the first administrator and opens the dashboard', async () => {
  const token = readSetupToken();

  await page.goto('/setup');
  await page.getByLabel('Setup token').fill(token);
  await page.getByLabel('Username', { exact: true }).fill(ADMIN.username);
  await page.getByLabel('Password', { exact: true }).fill(ADMIN.password);
  await page.getByLabel('Repeat password').fill(ADMIN.password);
  await page.getByRole('button', { name: 'Create administrator' }).click();

  await expect(page.getByRole('heading', { name: 'Monitors', exact: true })).toBeVisible();
  await expect(page.getByRole('button', { name: ADMIN.username })).toBeVisible();
});

test('sign out, a wrong password is rejected, the right one signs in', async () => {
  await page.getByRole('button', { name: ADMIN.username }).click();
  await page.getByRole('menuitem', { name: 'Sign out' }).click();
  await expect(page).toHaveURL(/\/login$/);

  await page.getByLabel('Username', { exact: true }).fill(ADMIN.username);
  await page.getByLabel('Password', { exact: true }).fill(`wrong-${ADMIN.password}`);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(
    page.getByRole('alert').filter({ hasText: 'Invalid username or password.' }),
  ).toBeVisible();

  await page.getByLabel('Password', { exact: true }).fill(ADMIN.password);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page.getByRole('heading', { name: 'Monitors', exact: true })).toBeVisible();
});

test('an HTTP monitor created in the editor turns Up without a reload', async () => {
  await page.getByRole('link', { name: 'New monitor' }).first().click();
  await expect(page).toHaveURL(/\/monitors\/new$/);

  await page.getByLabel('Name', { exact: true }).fill(MONITOR_NAME);
  await page.getByLabel('Monitor type').click();
  await page.getByRole('option', { name: 'HTTP(S)' }).click();
  await page.getByLabel('URL', { exact: true }).fill(`${TARGET_URL}/`);
  await page.getByLabel('Interval (seconds)').fill('20');
  await page.getByLabel('Retries', { exact: true }).fill('0');
  await page.getByRole('button', { name: 'Save', exact: true }).click();

  await expect(page).toHaveURL(/\/monitors\/[^/]+$/);
  await expect(page.getByRole('heading', { name: MONITOR_NAME, exact: true })).toBeVisible();

  // Live update over WebSocket: the page is not reloaded while waiting.
  await expect(page.locator('app-status-badge').first()).toHaveText('Up', { timeout: 45_000 });
});

test('target answering 503 turns the monitor Down live and opens an incident', async ({
  request,
}) => {
  const down = await request.get(`${TARGET_URL}/__down`);
  expect(down.ok()).toBeTruthy();

  // Two intervals (40 s) plus 20 s of slack.
  await expect(page.locator('app-status-badge').first()).toHaveText('Down', { timeout: 60_000 });

  await navLink('Incidents').click();
  await expect(page.getByRole('heading', { name: 'Incidents', exact: true })).toBeVisible();
  await expect(page.getByRole('main').getByText(MONITOR_NAME).first()).toBeVisible();

  const up = await request.get(`${TARGET_URL}/__up`);
  expect(up.ok()).toBeTruthy();
});

test('a notification channel is listed with a masked target', async () => {
  await navLink('Notification channels').click();
  await page.getByRole('link', { name: 'New channel' }).click();
  await expect(page).toHaveURL(/\/channels\/new$/);

  await page.getByLabel('Name', { exact: true }).fill(CHANNEL_NAME);
  await page.getByLabel('Service', { exact: true }).click();
  await page.getByRole('option', { name: 'Expert: enter URL' }).click();
  await page.getByLabel('Shoutrrr URL').fill(CHANNEL_URL);
  await page.getByRole('checkbox', { name: 'Down' }).check();
  await page.getByRole('button', { name: 'Save', exact: true }).click();

  await expect(page).toHaveURL(/\/channels$/);
  const card = page.locator('li.card').filter({
    has: page.getByRole('heading', { name: CHANNEL_NAME, exact: true }),
  });
  await expect(card).toBeVisible();
  await expect(card.locator('code')).toContainText('***');
  await expect(card.locator('code')).not.toContainText('e2e-secret');
});

test('German labels and the dark theme are applied', async () => {
  await page.getByRole('button', { name: 'Language' }).click();
  await page.getByRole('menuitem', { name: 'Deutsch' }).click();
  await expect(navLink('Benachrichtigungskanäle')).toBeVisible();

  const themeToggle = page.getByRole('button', { name: /^(Theme|Design):/ });
  await themeToggle.click(); // system -> light
  await expect(page.locator('html')).toHaveAttribute('data-theme', 'light');
  await themeToggle.click(); // light -> dark
  await expect(page.locator('html')).toHaveAttribute('data-theme', 'dark');
});

const PAGE_TITLE = 'E2E Public Status';
const PAGE_SLUG = 'e2e-public-status';
/** The public name must differ from the internal monitor name, which must stay private. */
const PUBLIC_ENTRY_NAME = 'E2E public API';

/** Pages of the tenant card in the status page list, found by the title. */
const statusPageCard = (title: string) =>
  page.locator('li.card').filter({
    has: page.getByRole('heading', { name: title, exact: true }),
  });

test('the UI switches back to English for the status page steps', async () => {
  await page.getByRole('button', { name: /^(Language|Sprache)$/ }).click();
  await page.getByRole('menuitem', { name: 'English' }).click();
  await expect(navLink('Status pages')).toBeVisible();
});

test('a new status page is a draft and its address answers 404', async ({ request }) => {
  await navLink('Status pages').click();
  await expect(page).toHaveURL(/\/status-pages$/);
  await page.getByRole('link', { name: 'New status page', exact: true }).first().click();
  await expect(page).toHaveURL(/\/status-pages\/new$/);

  await page.getByLabel('Title', { exact: true }).fill(PAGE_TITLE);
  await page.getByLabel('Address (slug)', { exact: true }).fill(PAGE_SLUG);
  await page.getByRole('button', { name: 'Add group', exact: true }).click();
  await page.getByLabel('Group name', { exact: true }).fill('Core');
  await page.getByLabel('Search monitors', { exact: true }).fill(MONITOR_NAME);
  await page.getByRole('button', { name: `Add ${MONITOR_NAME} to Core`, exact: true }).click();
  await page.getByLabel('Public name', { exact: true }).fill(PUBLIC_ENTRY_NAME);
  await page.getByRole('button', { name: 'Save', exact: true }).click();

  await expect(page).toHaveURL(/\/status-pages$/);
  const card = statusPageCard(PAGE_TITLE);
  await expect(card).toBeVisible();
  await expect(card.getByText('Draft', { exact: true })).toBeVisible();

  const draft = await request.get(`/status/${PAGE_SLUG}`);
  expect(draft.status()).toBe(404);
});

test('publishing through the list with the confirm dialog makes the page public', async () => {
  const card = statusPageCard(PAGE_TITLE);
  await card.getByRole('button', { name: `Publish ${PAGE_TITLE}`, exact: true }).click();
  const dialog = page.getByRole('alertdialog');
  await expect(dialog).toContainText(`Publish ${PAGE_TITLE}?`);
  await dialog.getByRole('button', { name: 'Publish', exact: true }).click();

  await expect(card.getByText('Published', { exact: true })).toBeVisible();
  await expect(
    card.getByRole('button', { name: `Withdraw publication of ${PAGE_TITLE}`, exact: true }),
  ).toBeVisible();
});

test('the public page without a login shows the public name and no internal data', async ({
  browser,
  request,
}) => {
  const visitor = await browser.newContext();
  try {
    const visitorPage = await visitor.newPage();
    const problems: string[] = [];
    visitorPage.on('console', (msg) => {
      if (msg.type() === 'error') {
        problems.push(msg.text());
      }
    });
    visitorPage.on('pageerror', (err) => problems.push(err.message));

    const response = await visitorPage.goto(`/status/${PAGE_SLUG}`);
    expect(response?.status()).toBe(200);
    await expect(visitorPage).toHaveTitle(new RegExp(`\\| ${PAGE_TITLE}$`));
    await expect(visitorPage.locator('p.site')).toHaveText(PAGE_TITLE);
    await expect(visitorPage.locator('li.entry h3')).toHaveText(PUBLIC_ENTRY_NAME);

    const rendered = await visitorPage.content();
    const raw = await (await request.get(`/status/${PAGE_SLUG}`)).text();
    for (const html of [rendered, raw]) {
      expect(html).not.toContain(MONITOR_NAME);
      expect(html).not.toContain(TARGET_URL);
    }
    expect(problems).toEqual([]);
  } finally {
    await visitor.close();
  }
});

test('withdrawing the publication makes the address answer 404 at once', async ({ request }) => {
  await navLink('Status pages').click();
  await expect(page).toHaveURL(/\/status-pages$/);
  const card = statusPageCard(PAGE_TITLE);
  await card
    .getByRole('button', { name: `Withdraw publication of ${PAGE_TITLE}`, exact: true })
    .click();
  const dialog = page.getByRole('alertdialog');
  await dialog.getByRole('button', { name: 'Withdraw', exact: true }).click();

  await expect(card.getByText('Draft', { exact: true })).toBeVisible();
  const withdrawn = await request.get(`/status/${PAGE_SLUG}`);
  expect(withdrawn.status()).toBe(404);
});
