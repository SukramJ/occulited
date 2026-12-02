import {type Page} from '@playwright/test';
import {expect, test} from './fixtures';

// openccu-lite task 532: the check of a system update at the first start after it. occulited
// wrote down before the reboot what the update was to install and how the system looked, and
// held the system against that afterwards; the Updates page says "the update to X succeeded" or
// what differs, until the administrator has acknowledged it, and keeps the history of the updates.

const OK = {started: '2026-12-02T12:01:00Z', checked: '2026-12-02T12:10:30Z', file: 'openccu-lite-aarch64-rpi3-2.1.0-rc.1.zip', from: '2.1.0-rc.0', target: '2.1.0-rc.1', to: '2.1.0-rc.1', ok: true, problems: [], acknowledged: false};
const PROBLEMS = {...OK, ok: false, problems: [
    {code: 'addon-inactive', subject: 'hmm'},
    {code: 'config-changed', subject: '/etc/config/rfd.conf'},
    {code: 'unit-failed', subject: 'addon-hmm'},
]};
const NOT_INSTALLED = {...OK, to: '2.1.0-rc.0', ok: false, problems: [{code: 'version', expected: '2.1.0-rc.1', found: '2.1.0-rc.0'}]};
const OLDER = {started: '2026-11-20T08:00:00Z', checked: '2026-11-20T08:09:00Z', file: 'openccu-lite-aarch64-rpi3-2.1.0-rc.0.zip', from: '2.0.2', target: '2.1.0-rc.0', to: '2.1.0-rc.0', ok: true, problems: [], acknowledged: true};

/** The Updates page's API with a last update: `m.health` is what GET /system-update says, `m.acks` counts the acknowledgements. */
async function withHealth(page: Page, health: Record<string, unknown> | null) {
    const m = {health, acks: 0, history: [] as Record<string, unknown>[]};
    await page.route('**/api/system/v1/system-update', async (route) => {
        if (route.request().method() !== 'GET') return route.fallback();
        const response = await route.fetch();
        const j = await response.json();
        j.health = m.health;
        await route.fulfill({response, json: j});
    });
    await page.route('**/api/system/v1/system-update/history', (route) => route.fulfill({json: {history: m.history}}));
    await page.route('**/api/system/v1/system-update/history/ack', (route) => {
        m.acks++;
        const latest = (m.health?.latest ?? null) as Record<string, unknown> | null;
        if (latest) {
            m.health = {...m.health, latest: {...latest, acknowledged: true}};
            m.history = m.history.map((r, i) => (i === 0 ? {...r, acknowledged: true} : r));
        }
        return route.fulfill({json: {acknowledged: true, latest: m.health?.latest ?? null}});
    });
    return m;
}

for (const lang of [
    {code: 'en', ok: 'The update to 2.1.0-rc.1 succeeded.', differs: 'The update to 2.1.0-rc.1 is installed, but something differs from before:', failed: 'The update to 2.1.0-rc.1 was not installed.',
        problems: ['The addon hmm ran before the update and does not run now.', '/etc/config/rfd.conf has changed.', 'The service addon-hmm has failed.'],
        version: 'The system runs 2.1.0-rc.0, not 2.1.0-rc.1: the update was not installed. The recovery system\'s messages are in the log.',
        pending: 'An update was installed. It is checked a few minutes after the start: the version, the addons, the configuration, the services.',
        history: 'Update history', rows: ['succeeded', '3 differences'], before: 'Before: 2.1.0-rc.0.'},
    {code: 'de', ok: 'Update auf 2.1.0-rc.1 erfolgreich.', differs: 'Das Update auf 2.1.0-rc.1 ist installiert, aber etwas ist anders als zuvor:', failed: 'Das Update auf 2.1.0-rc.1 wurde nicht installiert.',
        problems: ['Das Addon hmm lief vor dem Update und läuft jetzt nicht.', '/etc/config/rfd.conf hat sich geändert.', 'Der Dienst addon-hmm ist fehlgeschlagen.'],
        version: 'Das System läuft mit 2.1.0-rc.0, nicht mit 2.1.0-rc.1: Das Update wurde nicht installiert. Die Meldungen des Recovery-Systems stehen im Protokoll.',
        pending: 'Ein Update wurde installiert. Es wird wenige Minuten nach dem Start geprüft: die Version, die Addons, die Konfiguration, die Dienste.',
        history: 'Update-Verlauf', rows: ['erfolgreich', '3 Abweichungen'], before: 'Zuvor: 2.1.0-rc.0.'},
]) {
    test(`after an update: it succeeded, said once and acknowledged (${lang.code})`, async ({page}) => {
        await page.addInitScript((code) => localStorage.setItem('ol.language', code), lang.code);
        const m = await withHealth(page, {latest: OK, pending: false});
        m.history = [OK, OLDER];
        await page.goto('/system/updates');
        const notice = page.locator('[data-update-result]');
        await expect(notice).toHaveAttribute('data-update-result', 'ok');
        await expect(notice.locator('[data-update-result-headline]')).toHaveText(lang.ok);
        await expect(notice).toContainText(lang.before);
        await expect(notice.locator('[data-update-result-problems]')).toHaveCount(0);
        await expect(notice).not.toHaveClass(/error/);
        // the history, opened: both updates, the newest first
        await page.getByText(lang.history, {exact: true}).click();
        const rows = page.locator('[data-update-history-row]');
        await expect(rows).toHaveCount(2);
        await expect(rows.nth(0)).toContainText('2.1.0-rc.0 → 2.1.0-rc.1');
        await expect(rows.nth(0)).toContainText(lang.rows[0]!);
        await expect(rows.nth(1)).toContainText('2.0.2 → 2.1.0-rc.0');
        // acknowledged: the notice goes, the history stays
        await notice.locator('[data-update-result-ack]').click();
        await expect(notice).toHaveCount(0);
        expect(m.acks).toBe(1);
        await expect(page.getByText(lang.history, {exact: true})).toBeVisible();
        await expect(rows).toHaveCount(2);
    });

    test(`after an update: what differs, in words, with the error border (${lang.code})`, async ({page}) => {
        await page.addInitScript((code) => localStorage.setItem('ol.language', code), lang.code);
        const m = await withHealth(page, {latest: OK, pending: false});
        await page.goto('/system/updates');
        const notice = page.locator('[data-update-result]');
        const ack = notice.locator('[data-update-result-ack]');
        await expect(notice.locator('[data-update-result-headline]')).toHaveText(lang.ok);
        const okBox = await ack.boundingBox();
        const okBorder = await notice.evaluate((el) => getComputedStyle(el).borderTopColor);

        m.health = {latest: PROBLEMS, pending: false};
        m.history = [PROBLEMS, OLDER];
        await page.reload();
        await expect(notice).toHaveAttribute('data-update-result', 'problems');
        await expect(notice.locator('[data-update-result-headline]')).toHaveText(lang.differs);
        await expect(notice.locator('[data-update-result-problems] li')).toHaveText(lang.problems);
        await expect(notice).toHaveClass(/error/);
        // the button keeps its box whatever the headline says; the border is the error's, from the theme
        expect(await ack.boundingBox()).toEqual(okBox);
        const border = await notice.evaluate((el) => getComputedStyle(el).borderTopColor);
        expect(border).not.toBe(okBorder);
        expect(border).not.toBe('rgba(0, 0, 0, 0)');
        // two entries of one update (its check ran twice, seen in the lab when an expectation was put back): both are listed
        m.history = [PROBLEMS, {...OK, checked: '2026-12-02T12:09:00Z'}, OLDER];
        await page.getByText(lang.history, {exact: true}).click();
        await expect(page.locator('[data-update-history-row]')).toHaveCount(3);
        await expect(page.locator('[data-update-history-row]').first()).toContainText(lang.rows[1]!);
        await expect(page.locator('[data-update-history-row]').first()).toHaveAttribute('data-update-history-row', 'problems');

        // the update that never arrived: the old version still runs, and the log is one click away
        m.health = {latest: NOT_INSTALLED, pending: false};
        await page.reload();
        await expect(notice.locator('[data-update-result-headline]')).toHaveText(lang.failed);
        await expect(notice.locator('[data-update-result-problems] li')).toContainText(lang.version);
        await expect(notice.locator('[data-update-result-problems] a')).toHaveAttribute('href', '/system/log?tag=recovery');
        expect(await ack.boundingBox()).toEqual(okBox);
    });

    test(`after an update: the check has not run yet (${lang.code})`, async ({page}) => {
        await page.addInitScript((code) => localStorage.setItem('ol.language', code), lang.code);
        await withHealth(page, {latest: null, pending: true});
        await page.goto('/system/updates');
        await expect(page.locator('[data-update-result]')).toHaveAttribute('data-update-result', 'pending');
        await expect(page.locator('[data-update-result]')).toHaveText(lang.pending);
        await expect(page.locator('[data-update-result-ack]')).toHaveCount(0);
        await expect(page.locator('[data-update-history]')).toHaveCount(0);
    });
}

test('no update was checked yet: nothing is shown; an acknowledged one leaves only the history', async ({page}) => {
    const m = await withHealth(page, {latest: null, pending: false});
    await page.goto('/system/updates');
    await expect(page.getByRole('heading', {name: 'System update'})).toBeVisible();
    await expect(page.locator('[data-update-result]')).toHaveCount(0);
    await expect(page.locator('[data-update-history]')).toHaveCount(0);
    m.health = {latest: {...OK, acknowledged: true}, pending: false};
    m.history = [{...OK, acknowledged: true}];
    await page.reload();
    await expect(page.locator('[data-update-result]')).toHaveCount(0);
    await expect(page.locator('[data-update-history]')).toBeVisible();
    // an older system that sends no health at all
    m.health = null;
    await page.reload();
    await expect(page.getByRole('heading', {name: 'System update'})).toBeVisible();
    await expect(page.locator('[data-update-result]')).toHaveCount(0);
});

test('Status: an update after which something differs is a warning that leads to the Updates page', async ({page}) => {
    const w = {id: 'system-update-health', variant: '2026-12-02T12:01:00Z', severity: 'warning', href: '/system/updates#system-update', params: {target: '2.1.0-rc.1', running: '2.1.0-rc.1', count: 3}};
    await page.route('**/api/system/v1/warnings', (route) => route.fulfill({json: {warnings: [w], periods: [1, 7, 90]}}));
    await page.goto('/');
    await expect(page.locator('[data-warnings] [data-notice="system-update-health"]')).toContainText('After the update to 2.1.0-rc.1 something differs from before it: 3 findings on the Updates page.');
});

test('Status: an update that was not installed says which version still runs', async ({page}) => {
    await page.addInitScript(() => localStorage.setItem('ol.language', 'de'));
    const w = {id: 'system-update-health', variant: '2026-12-02T12:01:00Z', severity: 'warning', href: '/system/updates#system-update', params: {target: '2.1.0-rc.1', running: '2.1.0-rc.0', count: 1}};
    await page.route('**/api/system/v1/warnings', (route) => route.fulfill({json: {warnings: [w], periods: [1, 7, 90]}}));
    await page.goto('/');
    await expect(page.locator('[data-warnings] [data-notice="system-update-health"]')).toContainText('Das Update auf 2.1.0-rc.1 wurde nicht installiert: Das System läuft weiter mit 2.1.0-rc.0.');
});
