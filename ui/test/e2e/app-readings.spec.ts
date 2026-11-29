import {type Page} from '@playwright/test';
import {expect, test} from './fixtures';

// occulited task 202: a generic readings tile for a channel whose values carry no CONTROL - the homebrew distance and
// fill level sensors (their real descriptions, the stub's HB_CHANNELS). The tile: the first value with its unit and how
// old it is, in a line reserved on every tile; the sheet: every value with its unit and when it changed.
const ROOM: Record<string, string> = {'BidCos-RF.HBD0000001:1': 'Abstand Garage', 'BidCos-RF.HBL0000001:1': 'Zisterne'};

async function open(page: Page, baseURL: string, lang: 'en' | 'de' = 'en') {
    await page.addInitScript((l) => localStorage.setItem('ol.language', l), lang);
    await page.context().addCookies([{name: 'stub-app', value: `rd-${Math.random().toString(36).slice(2)}`, url: baseURL}, {name: 'stub-hb', value: '1', url: baseURL}]);
    await page.route('**/api/meta/v1/snapshot', async (r) => {
        const res = await r.fetch();
        const json = await res.json();
        json.enums.rooms.tree.push({id: 'hb', name: 'Homebrew'});
        for (const [ref, name] of Object.entries(ROOM)) json.objects[ref] = {name, enums: ['rooms/hb'], meta: {}};
        await r.fulfill({response: res, json});
    });
    await page.goto('/app/e/rooms/hb');
    await expect(page.locator('[data-app-tile]')).toHaveCount(2);
}
const tile = (page: Page, ref: string) => page.locator(`[data-app-tile="${ref}"]`);
/** a value as the device reports it: an event on the stream */
async function report(page: Page, address: string, key: string, value: unknown) {
    const r = await page.request.post('/api/rpc/v1/json/BidCos-RF', {headers: {'X-Occulite-Request': '1'}, data: [{jsonrpc: '2.0', id: 1, method: 'setValue', params: [address, key, value]}]});
    expect(r.ok()).toBe(true);
}

test('the tiles show the first value with its unit; a report shows its age, and the tile keeps its box', async ({page, baseURL}) => {
    await open(page, baseURL!);
    const dist = tile(page, 'BidCos-RF.HBD0000001:1');
    await expect(dist).toHaveAttribute('data-app-widget', 'readings');
    await expect(dist.locator('[data-app-state]')).toHaveText('123.4 cm');
    await expect(tile(page, 'BidCos-RF.HBL0000001:1').locator('[data-app-state]')).toHaveText('63 %');
    // the age line is reserved before a value's change is known
    const dur = dist.locator('.app-tile-dur');
    await expect(dur).toHaveText('');
    const before = await dist.boundingBox();
    await report(page, 'HBD0000001:1', 'DISTANCE', 98.7);
    await expect(dist.locator('[data-app-state]')).toHaveText('98.7 cm');
    await expect(dur).toHaveText('just now');
    expect(await dist.boundingBox()).toEqual(before);
});

test('the sheet lists every value with its unit, and when it changed', async ({page, baseURL}) => {
    await open(page, baseURL!);
    const lev = tile(page, 'BidCos-RF.HBL0000001:1');
    await expect(lev.locator('[data-app-state]')).toHaveText('63 %');
    await report(page, 'HBL0000001:1', 'FILLING_LEVEL', 64);
    await expect(lev.locator('[data-app-state]')).toHaveText('64 %');
    await lev.locator('.app-tile-name').click();
    const list = page.locator('.app-sheet dl[data-sheet="all-readings"]');
    await expect(list.locator('dt')).toHaveText(['Filling level', 'Filling liter', 'Battery voltage', 'Filling height']);
    await expect(list.locator('dd')).toHaveText(['64 %', '1890 L', '3.1 V', '82 cm']);
    await expect(page.locator('.app-sheet [data-sheet-since]')).toContainText('changed on');
});

test('in German: the decimal comma, the age and the sheet', async ({page, baseURL}) => {
    await open(page, baseURL!, 'de');
    const dist = tile(page, 'BidCos-RF.HBD0000001:1');
    await expect(dist.locator('[data-app-state]')).toHaveText('123,4 cm');
    await report(page, 'HBD0000001:1', 'DISTANCE', 98.7);
    await expect(dist.locator('.app-tile-dur')).toHaveText('gerade eben');
    await dist.locator('.app-tile-name').click();
    await expect(page.locator('.app-sheet dl[data-sheet="all-readings"] dd')).toHaveText(['98,7 cm', '2,9 V']);
    await expect(page.locator('.app-sheet [data-sheet-since]')).toContainText('geändert am');
});
