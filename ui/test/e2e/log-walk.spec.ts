import {expect, test} from '@playwright/test';

// occulited B-226: with the journal's copies on a stick, a read over every boot answers from the
// running boot first and may come back short of a page with more to come (`older`); the page then
// reads on from its oldest line by itself. A read that runs into its time limit says so in the
// page's words, not journalctl's, and offers to try again.

const LOG = /\/api\/system\/v1\/log\?/;

function line(i: number, boot: string) {
    const ts = new Date(Date.UTC(2026, 11, 7, 10, 0, i)).toISOString();
    return {time: ts.slice(11, 19), timestamp: ts, message: `line ${i} of ${boot}`, tag: 'rfd', unit: 'rfd', severity: 'info', cursor: `s=1;i=${i};b=${boot};m=1;t=1;x=1`};
}

test('a short page with more to come reads on by itself', async ({page}) => {
    const asked: string[] = [];
    await page.route(LOG, (route) => {
        const q = new URL(route.request().url()).searchParams;
        asked.push(q.get('before') ?? '');
        const before = q.get('before');
        const body = before
            ? {lines: [line(1, 'e1'), line(2, 'e1')], source: 'journald', older: false, newer: true}
            : {lines: [line(10, 'b0'), line(11, 'b0'), line(12, 'b0')], source: 'journald', older: true, newer: false};
        return route.fulfill({status: 200, contentType: 'application/json', body: JSON.stringify(body)});
    });
    await page.goto('/system/log?unit=rfd');
    await expect(page.locator('.lg-box .ol-line')).toHaveCount(5);
    expect(asked).toEqual(['', 's=1;i=10;b=b0;m=1;t=1;x=1']);
    await expect(page.locator('[data-edge="start"]')).toHaveText('Start of the log');
    await expect(page.locator('.lg-failed')).toHaveCount(0);
});

for (const [lang, text, retry] of [
    ['en', 'Reading the log took longer than 20 seconds - the system may be busy. Try again, or choose one boot.', 'Try again'],
    ['de', 'Das Lesen des Protokolls dauerte länger als 20 Sekunden - das System ist womöglich ausgelastet. Versuchen Sie es erneut, oder wählen Sie einen Systemstart.', 'Erneut versuchen'],
] as const) {
    test(`a read at its time limit says so in its words (${lang})`, async ({page}) => {
        if (lang === 'de') await page.addInitScript(() => localStorage.setItem('ol.language', 'de'));
        let slow = true;
        await page.route(LOG, (route) =>
            slow
                ? route.fulfill({status: 200, contentType: 'application/json', body: JSON.stringify({lines: [], source: 'journald', error: 'reading the journal took too long (20s): journalctl: signal: killed', error_code: 'timeout'})})
                : route.continue(),
        );
        await page.goto('/system/log?unit=rfd');
        const state = page.locator('.lg-failed');
        await expect(state.locator('.ol-notice.error, [data-loading]').first()).toContainText(text);
        await expect(page.getByText('context deadline exceeded')).toHaveCount(0);
        await expect(page.getByText('signal: killed')).toHaveCount(0);
        const again = state.locator('[data-log-retry]');
        await expect(again).toHaveText(retry);
        slow = false;
        await again.click();
        await expect(page.locator('.lg-box .ol-line').first()).toBeVisible();
    });
}
