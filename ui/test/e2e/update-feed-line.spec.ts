import {type Page, type Route} from '@playwright/test';
import {expect, test} from './fixtures';
import {fitsWindow} from './scroll';

// occulited B-215: the Updates page's release line said "No release check yet." with "checked <date>" beside it.
// The time belongs to an answer - a release, none in the channel, or a failure; without an answer the line stands
// alone. A system is in that state before its first check (after every start, for a few minutes) and then has no
// time either; a time without an answer came from a 304 that confirmed an answer the channel's change had just
// dropped (fixed in internal/sysupdate with this), and from the stub.

const CHECKED = '2026-12-01T09:30:00Z';

async function feedIs(page: Page, feed: Record<string, unknown>) {
    await page.route('**/api/system/v1/system-update', async (route: Route) => {
        if (route.request().method() !== 'GET') return route.fallback();
        const response = await route.fetch();
        const j = await response.json();
        j.feed = {...j.feed, ...feed};
        await route.fulfill({response, json: j});
    });
}
const none = (page: Page) => page.locator('[data-release-none]');
const checked = (page: Page) => page.locator('[data-release-checked]');

for (const l of [
    {code: 'en', none: 'No release check yet.', off: 'The daily release check is off.', word: 'checked'},
    {code: 'de', none: 'Noch keine Release-Prüfung.', off: 'Die tägliche Release-Prüfung ist aus.', word: 'geprüft'},
]) {
    test(`before the first check: one line, no time (${l.code})`, async ({page}) => {
        await page.addInitScript((code) => localStorage.setItem('ol.language', code), l.code);
        await page.goto('/system/updates');
        await expect(none(page)).toHaveText(l.none);
        await expect(checked(page)).toHaveCount(0);
        await expect(page.locator('[data-installed]')).toBeVisible();
        await expect(page.getByText(new RegExp(`${l.word} \\d`))).toHaveCount(0);
        expect(await fitsWindow(page)).toBe(true);
    });

    test(`a check time without an answer is not shown beside "no check yet" (${l.code})`, async ({page}) => {
        await page.addInitScript((code) => localStorage.setItem('ol.language', code), l.code);
        await feedIs(page, {checked: CHECKED, available: null, error: '', none_in_channel: false});
        await page.goto('/system/updates');
        await expect(none(page)).toHaveText(l.none);
        await expect(checked(page)).toHaveCount(0);
    });

    test(`the daily check switched off, never checked: one line (${l.code})`, async ({page}) => {
        await page.addInitScript((code) => localStorage.setItem('ol.language', code), l.code);
        await feedIs(page, {enabled: false, checked: CHECKED});
        await page.goto('/system/updates');
        await expect(none(page)).toHaveText(l.off);
        await expect(checked(page)).toHaveCount(0);
    });
}

test('an answer carries its time: a release, the installed one, none in the channel, a failed check', async ({page}) => {
    const release = {version: '9.0.0', name: 'openccu-lite-x86_64-ova-9.0.0.zip', size: 1, newer: true};
    let feed: Record<string, unknown> = {checked: CHECKED, available: release};
    await page.route('**/api/system/v1/system-update', async (route: Route) => {
        if (route.request().method() !== 'GET') return route.fallback();
        const response = await route.fetch();
        const j = await response.json();
        j.feed = {...j.feed, ...feed};
        await route.fulfill({response, json: j});
    });
    await page.goto('/system/updates');
    await expect(page.locator('[data-release-available]')).toContainText('Release 9.0.0 is available.');
    await expect(checked(page)).toHaveText(/^checked .*2026/);
    feed = {checked: CHECKED, available: null, none_in_channel: true};
    await page.reload();
    await expect(none(page)).toHaveText('No release in the Stable channel yet.');
    await expect(checked(page)).toHaveText(/^checked .*2026/);
    feed = {checked: CHECKED, available: null, error: 'feed: HTTP 500'};
    await page.reload();
    await expect(none(page)).toContainText('Release check failed');
    await expect(checked(page)).toHaveText(/^checked .*2026/);
});

test('"Check now" brings the answer and its time', async ({page}) => {
    await page.route('**/api/system/v1/system-update/check', (route) =>
        route.fulfill({json: {feed: {enabled: true, channel: 'stable', checked: CHECKED, available: {version: '9.0.0', name: 'openccu-lite-x86_64-ova-9.0.0.zip', size: 1, newer: true}}}}));
    await page.goto('/system/updates');
    await expect(none(page)).toHaveText('No release check yet.');
    await expect(checked(page)).toHaveCount(0);
    await page.locator('[data-check-daily="system-update"]').getByRole('button', {name: 'Check now'}).click();
    await expect(page.locator('[data-release-available]')).toContainText('Release 9.0.0 is available.');
    await expect(none(page)).toHaveCount(0);
    await expect(checked(page)).toHaveText(/^checked .*2026/);
});
