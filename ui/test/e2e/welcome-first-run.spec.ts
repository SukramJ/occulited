import {expect, test} from './fixtures';

// occulited B-200: whether the welcome page follows the setup is the system's answer
// (first_run), not a mark in the browser - a factory reset wipes the system, not the browser's
// storage, and the same browser on the same address never saw the welcome page again.
const ANSWER = {sid: 'S1e2t3u4p5', user: 'admin', role: 'admin', level: 'administer', account_id: '0c0ffee0', must_change_password: false};

async function setUp(page: import('@playwright/test').Page, firstRun: boolean | undefined, accessReset = false) {
    let signedIn = false;
    await page.route('**/api/auth/v1/state*', (r) => r.fulfill({json: signedIn
        ? {setup_required: false, authenticated: true, user: 'admin', role: 'admin', level: 'administer', must_change_password: false, sid: ANSWER.sid, method: 'password'}
        : {setup_required: true, authenticated: false, ...(accessReset ? {access_reset: true} : {})}}));
    await page.route('**/api/auth/v1/setup', (r) => {
        signedIn = true;
        return r.fulfill({json: firstRun === undefined ? ANSWER : {...ANSWER, first_run: firstRun}});
    });
    await page.goto('/');
    await expect(page.getByRole('button', {name: 'Create administrator'})).toBeVisible();
    const pw = page.locator('input[type=password]');
    await page.getByLabel('Username').fill('admin');
    await pw.nth(0).fill('first-run-pass-1');
    await pw.nth(1).fill('first-run-pass-1');
    await page.getByRole('button', {name: 'Create administrator'}).click();
}

test('a factory-reset system shows the welcome page although this browser finished it before', async ({page}) => {
    // the browser's mark from the run before the reset (the shell of 2.1.0-dev.1 and older wrote it)
    await page.addInitScript(() => { try { localStorage.setItem('ol.welcomed', '1'); } catch { /* ignore */ } });
    await setUp(page, true);
    await expect(page).toHaveURL(/\/welcome$/);
    await expect(page.locator('[data-welcome-intro]')).toBeVisible();
});

test('the setup after the recovery reset of the administrators is no first run: no welcome page', async ({page}) => {
    await setUp(page, false, true);
    await expect(page.getByRole('button', {name: 'Create administrator'})).toHaveCount(0);
    await expect(page).not.toHaveURL(/\/welcome$/);
});

test('an answer without first_run opens no welcome page', async ({page}) => {
    await setUp(page, undefined);
    await expect(page.getByRole('button', {name: 'Create administrator'})).toHaveCount(0);
    await expect(page).not.toHaveURL(/\/welcome$/);
});
