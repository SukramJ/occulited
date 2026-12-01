import {type Page} from '@playwright/test';
import {expect, test} from './fixtures';

// occulited B-108 (the maintainer, 2026-10-23, on production): a click on a locked lock's disc showed "open" for a
// moment, then "Öffnet …" with the spinner. A click that starts an action shows the action at once and never the target
// state before the device reports it reached - whether the device's activity report comes before the write's answer,
// after it, or after an echo of the target state. The tile's state line is recorded on every DOM change.

const HMIP_BLIND = 'HmIP-RF.000B10:4';
const BIDCOS_BLIND = 'BidCos-RF.LEQ0000001:1';
const DLD = 'HmIP-RF.000B20:1';
const KEYMATIC = 'BidCos-RF.KEQ9999999:1';
const THERMO = 'HmIP-RF.000ABC:1';
const DIMMER = 'HmIP-RF.000DD8:3';

async function kitchen(page: Page, baseURL: string, cookies: Record<string, string> = {}) {
    await page.context().addCookies([{name: 'stub-app', value: `app-${Math.random().toString(36).slice(2)}`, url: baseURL}, ...Object.entries(cookies).map(([name, value]) => ({name, value, url: baseURL}))]);
    await page.route('**/api/meta/v1/snapshot', async (r) => {
        const res = await r.fetch();
        const json = await res.json();
        json.objects[HMIP_BLIND] = {name: 'Rollladen Küche', enums: ['rooms/kueche'], meta: {}};
        json.objects[BIDCOS_BLIND] = {name: 'Jalousie Küche', enums: ['rooms/kueche'], meta: {}};
        json.objects[DLD] = {name: 'Haustür', enums: ['rooms/kueche'], meta: {}};
        json.objects[KEYMATIC] = {name: 'Kellertür', enums: ['rooms/kueche'], meta: {}};
        json.objects[THERMO] = {name: 'Küche Thermostat', enums: ['rooms/kueche'], meta: {}};
        json.objects[DIMMER] = {name: 'Küche Dimmer', enums: ['rooms/kueche'], meta: {}};
        await r.fulfill({response: res, json});
    });
    await page.goto('/app/e/rooms/kueche');
}

/** records every text the selector's element shows from now on, and whether its tile is lit */
async function record(page: Page, ref: string, selector = '[data-app-state]') {
    await page.evaluate(({ref, selector}) => {
        const w = window as unknown as {seen: Record<string, string[]>};
        w.seen ??= {};
        const seen: string[] = (w.seen[ref + selector] = []);
        const tile = document.querySelector(`[data-app-tile="${ref}"]`) ?? document;
        const note = () => {
            const el = (selector.startsWith('[data-sheet') ? document : tile).querySelector(selector);
            const text = `${el?.textContent ?? ''}${tile instanceof Element ? `|${tile.getAttribute('data-app-on')}` : ''}`;
            if (seen[seen.length - 1] !== text) seen.push(text);
        };
        note();
        new MutationObserver(note).observe(document.body, {subtree: true, childList: true, characterData: true, attributes: true});
    }, {ref, selector});
    return async () => page.evaluate((k) => (window as unknown as {seen: Record<string, string[]>}).seen[k], ref + selector);
}

for (const [order, cookies] of [['the report before the answer', {}], ['the report after the answer', {'stub-act-order': 'after'}], ['an echo of the target first', {'stub-echo': '1'}], ['an echo after the answer', {'stub-act-order': 'after', 'stub-echo': '1'}]] as const) {
    test(`a lock shows the action at once, never the target before it is reached (${order})`, async ({page, baseURL}) => {
        await kitchen(page, baseURL!, cookies);
        for (const ref of [KEYMATIC, DLD]) {
            const tile = page.locator(`[data-app-tile="${ref}"]`);
            await expect(tile.locator('[data-app-state]')).toHaveText('Locked');
            const seen = await record(page, ref);
            await tile.locator('[data-app-act]').click();
            await expect(tile.locator('[data-app-spin]')).toBeVisible();
            await expect(tile.locator('[data-app-state]')).toHaveText('Unlocked', {timeout: 5000});
            await expect(tile.locator('[data-app-spin]')).toHaveCount(0);
            // every frame: locked, then the action, then the new state - nothing in between
            expect(await seen()).toEqual(['Locked|0', 'Opening …|0', 'Unlocked|1']);
        }
    });

    test(`a blind shows the action at once, never the target level (${order})`, async ({page, baseURL}) => {
        await kitchen(page, baseURL!, cookies);
        for (const [ref, text, moving] of [[HMIP_BLIND, '30 % open|1', 'Moving up · 30 %|1'], [BIDCOS_BLIND, '80 % open|1', 'Moving down · 80 %|1']] as const) {
            const tile = page.locator(`[data-app-tile="${ref}"]`);
            await expect(tile.locator('[data-app-state]')).toHaveText(text.split('|')[0]!);
            const seen = await record(page, ref);
            await tile.locator('[data-app-act]').click();
            await expect(tile.locator('[data-app-spin]')).toBeVisible();
            await expect(tile.locator('[data-app-state]')).toHaveText(moving.split('|')[0]!);
            await expect(tile.locator('[data-app-act]')).toHaveAttribute('data-app-disc-action', 'stop');
            // the device's report ends the pending action (B-159: data-app-pending is what a spec waits for)
            await expect(tile).not.toHaveAttribute('data-app-pending');
            // STOP ends it and shows the real position
            await tile.locator('[data-app-act]').click();
            await expect(tile.locator('[data-app-spin]')).toHaveCount(0);
            await expect(tile.locator('[data-app-state]')).toHaveText(text.split('|')[0]!);
            expect(await seen()).toEqual([text, moving, text]);
        }
    });
}

test('the sheet: its buttons show the action at once too', async ({page, baseURL}) => {
    await kitchen(page, baseURL!, {'stub-act-order': 'after', 'stub-echo': '1'});
    await expect(page.locator(`[data-app-tile="${KEYMATIC}"] [data-app-state]`)).toHaveText('Locked');
    await page.locator(`[data-app-tile="${KEYMATIC}"]`).click();
    await expect(page.locator('[data-sheet="lock"]')).toBeVisible();
    const seen = await record(page, KEYMATIC, '[data-sheet-state]');
    await page.locator('[data-sheet="lock"] button', {hasText: 'Unlock'}).click();
    await expect(page.locator('[data-sheet-state]')).toHaveText('Opening …');
    await expect(page.locator('[data-sheet-state]')).toHaveText('Unlocked', {timeout: 5000});
    expect((await seen()).map((s) => s.split('|')[0])).toEqual(['Locked', 'Opening …', 'Unlocked']);
    await page.keyboard.press('Escape');
    // a blind's Up in the sheet: the action, not "100 % open"
    await expect(page.locator('[data-sheet="lock"]')).toHaveCount(0);
    await page.locator(`[data-app-tile="${HMIP_BLIND}"]`).click();
    await expect(page.locator('[data-sheet="blind"]')).toBeVisible();
    const blind = await record(page, HMIP_BLIND, '[data-sheet-state]');
    await page.locator('[data-sheet="blind"] button', {hasText: 'Up'}).click();
    await expect(page.locator('[data-sheet-state]')).toHaveText('Moving up · 30 %');
    // occulited B-159: Stop once the blind has reported its motion (the echo of the target and the activity, 300 ms after
    // the answer here) - the action is no longer pending then. A Stop before that report let the report arrive after it,
    // and the list held a late "Moving up · 100 %" when a loaded runner read it later than the stop's own report
    await expect(page.locator(`[data-app-tile="${HMIP_BLIND}"]`)).not.toHaveAttribute('data-app-pending');
    await expect(page.locator('[data-sheet-state]')).toHaveText('Moving up · 30 %');
    await page.locator('[data-sheet="blind"] button', {hasText: 'Stop'}).click();
    await expect(page.locator('[data-sheet-state]')).toHaveText('30 % open');
    expect((await blind()).map((s) => s.split('|')[0])).toEqual(['30 % open', 'Moving up · 30 %', '30 % open']);
});

test('a write error clears the action at once and says why', async ({page, baseURL}) => {
    await kitchen(page, baseURL!);
    await page.route('**/api/rpc/v1/json/BidCos-RF', async (route) => {
        if ((route.request().postData() ?? '').includes('"setValue"')) return route.fulfill({json: [{jsonrpc: '2.0', error: {code: -5, message: 'Invalid parameter or value'}, id: 1}]});
        return route.fallback();
    });
    const tile = page.locator(`[data-app-tile="${KEYMATIC}"]`);
    await expect(tile.locator('[data-app-state]')).toHaveText('Locked');
    await tile.locator('[data-app-act]').click();
    await expect(tile.locator('[data-app-state]')).toContainText('Invalid parameter');
    await expect(tile.locator('[data-app-spin]')).toHaveCount(0);
});

test('no report from the device: after the timeout the tile shows its real state again', async ({page, baseURL}) => {
    await page.clock.install();
    await kitchen(page, baseURL!);
    // the write is answered, and the device never reports (no event)
    await page.route('**/api/rpc/v1/json/BidCos-RF', async (route) => {
        if ((route.request().postData() ?? '').includes('"setValue"')) return route.fulfill({json: [{jsonrpc: '2.0', result: '', id: 1}]});
        return route.fallback();
    });
    const tile = page.locator(`[data-app-tile="${KEYMATIC}"]`);
    await expect(tile.locator('[data-app-state]')).toHaveText('Locked');
    await tile.locator('[data-app-act]').click();
    await expect(tile.locator('[data-app-state]')).toHaveText('Opening …');
    await page.clock.runFor(14_000);
    await expect(tile.locator('[data-app-state]')).toHaveText('Opening …');
    await page.clock.runFor(1_500);
    await expect(tile.locator('[data-app-state]')).toHaveText('Locked');
    await expect(tile.locator('[data-app-spin]')).toHaveCount(0);
});

// occulited B-203 (the maintainer, 2026-12-01): a tile ignores a device report that predates the latest action. The
// stub reports each action 1 s after the write's answer here, so the second click surely comes before the first report;
// the specs then wait past the last report and read every frame the tile or the sheet showed.
const LATE = {'stub-act-order': 'after', 'stub-act-ms': '1000'};
const PAST_THE_REPORTS = 2500;

for (const [order, cookies] of [['the report after the answer', LATE], ['an echo after the answer', {...LATE, 'stub-echo': '1'}]] as const) {
    test(`a Stop before the device's report: the late report of the action does not show (${order})`, async ({page, baseURL}) => {
        await kitchen(page, baseURL!, cookies);
        for (const [ref, text, moving] of [[HMIP_BLIND, '30 % open|1', 'Moving up · 30 %|1'], [BIDCOS_BLIND, '80 % open|1', 'Moving down · 80 %|1']] as const) {
            const tile = page.locator(`[data-app-tile="${ref}"]`);
            await expect(tile.locator('[data-app-state]')).toHaveText(text.split('|')[0]!);
            const seen = await record(page, ref);
            await tile.locator('[data-app-act]').click();
            await expect(tile.locator('[data-app-state]')).toHaveText(moving.split('|')[0]!);
            // the write is answered (the disc takes clicks again), and still pending: the device has not reported yet
            await expect(tile.locator('[data-app-act]')).not.toHaveAttribute('aria-busy', 'true');
            await expect(tile).toHaveAttribute('data-app-pending', /.*/);
            await tile.locator('[data-app-act]').click();
            await expect(tile.locator('[data-app-state]')).toHaveText(text.split('|')[0]!);
            await page.waitForTimeout(PAST_THE_REPORTS);
            await expect(tile.locator('[data-app-spin]')).toHaveCount(0);
            await expect(tile.locator('[data-app-state]')).toHaveText(text.split('|')[0]!);
            expect(await seen()).toEqual([text, moving, text]);
        }
    });
}

test('the sheet: Down before the report of Up - the late "moving up" does not show', async ({page, baseURL}) => {
    await kitchen(page, baseURL!, {...LATE, 'stub-echo': '1'});
    await expect(page.locator(`[data-app-tile="${HMIP_BLIND}"] [data-app-state]`)).toHaveText('30 % open');
    await page.locator(`[data-app-tile="${HMIP_BLIND}"]`).click();
    await expect(page.locator('[data-sheet="blind"]')).toBeVisible();
    const seen = await record(page, HMIP_BLIND, '[data-sheet-state]');
    await page.locator('[data-sheet="blind"] button', {hasText: 'Up'}).click();
    await expect(page.locator('[data-sheet-state]')).toHaveText('Moving up · 30 %');
    await expect(page.locator('[data-sheet="blind"] button', {hasText: 'Down'})).toBeEnabled();
    await page.locator('[data-sheet="blind"] button', {hasText: 'Down'}).click();
    await expect(page.locator('[data-sheet-state]')).toHaveText('Moving down · 30 %');
    // the device reports the motion down: nothing pending any more
    await expect(page.locator(`[data-app-tile="${HMIP_BLIND}"]`)).not.toHaveAttribute('data-app-pending', {timeout: 5000});
    await page.waitForTimeout(PAST_THE_REPORTS);
    await expect(page.locator('[data-sheet-state]')).toHaveText('Moving down · 30 %');
    await page.locator('[data-sheet="blind"] button', {hasText: 'Stop'}).click();
    await expect(page.locator('[data-sheet-state]')).toHaveText('30 % open', {timeout: 5000});
    expect((await seen()).map((s) => s.split('|')[0])).toEqual(['30 % open', 'Moving up · 30 %', 'Moving down · 30 %', '30 % open']);
});

test('a thermostat raised twice before its first report: the late first setpoint does not show', async ({page, baseURL}) => {
    await kitchen(page, baseURL!, {'stub-report-ms': '1000'});
    await expect(page.locator(`[data-app-tile="${THERMO}"] [data-app-set]`)).toContainText('21.5');
    await page.locator(`[data-app-tile="${THERMO}"]`).click();
    const setpoint = page.locator('[data-sheet="setpoint"] .sh-setpoint-value');
    await expect(setpoint).toHaveText('21.5 °C');
    const seen = await record(page, THERMO, '[data-sheet="setpoint"] .sh-setpoint-value');
    const raise = page.locator('[data-sheet="setpoint"] button[aria-label="Raise"]');
    await raise.click();
    await expect(setpoint).toHaveText('22.0 °C');
    await expect(raise).toBeEnabled();
    await raise.click();
    await expect(setpoint).toHaveText('22.5 °C');
    await page.waitForTimeout(PAST_THE_REPORTS);
    await expect(setpoint).toHaveText('22.5 °C');
    expect((await seen()).map((s) => s.split('|')[0])).toEqual(['21.5 °C', '22.0 °C', '22.5 °C']);
});

test('a dimmer switched off and on before its first report: the late "off" does not show', async ({page, baseURL}) => {
    await kitchen(page, baseURL!, {'stub-report-ms': '1000'});
    const tile = page.locator(`[data-app-tile="${DIMMER}"]`);
    await expect(tile).toHaveAttribute('data-app-on', '1');
    const seen = await record(page, DIMMER, '[data-app-act]');
    await tile.locator('[data-app-act]').click();
    await expect(tile).toHaveAttribute('data-app-on', '0');
    await tile.locator('[data-app-act]').click();
    await expect(tile).toHaveAttribute('data-app-on', '1');
    await page.waitForTimeout(PAST_THE_REPORTS);
    await expect(tile).toHaveAttribute('data-app-on', '1');
    expect((await seen()).map((s) => s.split('|')[1])).toEqual(['1', '0', '1']);
});

test('a Stop before the report, and the device never reports standing: its late motion shows after the wait', async ({page, baseURL}) => {
    await page.clock.install();
    await kitchen(page, baseURL!, LATE);
    // the device takes the Up, and the Stop is lost: the write is answered and nothing comes back for it
    await page.route('**/api/rpc/v1/json/HmIP-RF', async (route) => {
        if ((route.request().postData() ?? '').includes('"STOP"')) return route.fulfill({json: [{jsonrpc: '2.0', result: '', id: 1}]});
        return route.fallback();
    });
    const tile = page.locator(`[data-app-tile="${HMIP_BLIND}"]`);
    await expect(tile.locator('[data-app-state]')).toHaveText('30 % open');
    await tile.locator('[data-app-act]').click();
    await expect(tile.locator('[data-app-act]')).not.toHaveAttribute('aria-busy', 'true');
    await expect(tile).toHaveAttribute('data-app-pending', /.*/);
    await tile.locator('[data-app-act]').click();
    await expect(tile.locator('[data-app-state]')).toHaveText('30 % open');
    // the late report of the Up (the stub's 1 s are real time) is held
    await page.waitForTimeout(PAST_THE_REPORTS);
    await expect(tile.locator('[data-app-state]')).toHaveText('30 % open');
    // after the wait (10 s from the Stop) it is the device's last word
    await page.clock.runFor(10_000);
    await expect(tile.locator('[data-app-state]')).toHaveText('Moving up · 30 %');
});
