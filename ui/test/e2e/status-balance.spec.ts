import type {Page} from '@playwright/test';
import {expect, test} from './fixtures';
import {fitsWindow} from './scroll';

// occulited B-214: on a Raspberry Pi the Utilisation section has seven panels (the temperature is the seventh);
// three columns made that 3 + 3 + 1, Carrier sense alone in a row of its own. A count that leaves one panel
// alone is laid out in rows of nearly equal length (lib/balance.ts): 3 + 2 + 2 in three columns, and in two
// columns - where an odd count leaves no other way - the last panel takes its whole row. Every other count
// keeps the track the component cards share (task 54, status-columns.spec.ts).

const GRID = '.ol-gauges';

/** the panels per row, top to bottom, with each row's left and right edge and its panels' widths */
async function rows(page: Page) {
    return page.locator(`${GRID} > *`).evaluateAll((cards) => {
        const out: {n: number; left: number; right: number; widths: number[]}[] = [];
        let top = -Infinity;
        for (const c of cards) {
            const r = c.getBoundingClientRect();
            if (Math.abs(r.top - top) > 1) {
                out.push({n: 0, left: r.left, right: r.right, widths: []});
                top = r.top;
            }
            const row = out[out.length - 1]!;
            row.n++;
            row.right = r.right;
            row.widths.push(Math.round(r.width));
        }
        return out;
    });
}

async function pi(page: Page, baseURL: string) {
    await page.context().addCookies([{name: 'stub-thermal', value: 'pi', url: baseURL}]);
}

async function opened(page: Page, width: number) {
    await page.setViewportSize({width, height: 1000});
    await page.goto('/');
    await expect(page.locator('[data-component="HmIP-RF"]')).toBeVisible();
    await expect(page.locator(`${GRID} > *`).last()).toBeVisible();
}

test('a Pi\'s seven panels in three columns: 3 + 2 + 2, no panel alone, every row as wide as the grid', async ({page, baseURL}) => {
    await pi(page, baseURL!);
    await opened(page, 1440);
    await expect(page.locator('[data-temp-panel]')).toBeVisible();
    await expect(page.locator(`${GRID} > *`)).toHaveCount(7);
    await expect(page.locator(GRID)).toHaveAttribute('data-balanced', '3+2+2');
    const rs = await rows(page);
    expect(rs.map((r) => r.n)).toEqual([3, 2, 2]);
    const grid = (await page.locator(GRID).boundingBox())!;
    for (const r of rs) {
        expect(Math.abs(r.left - grid.x)).toBeLessThanOrEqual(1);
        expect(Math.abs(r.right - (grid.x + grid.width))).toBeLessThanOrEqual(1);
        // the panels of a row share it evenly
        expect(Math.max(...r.widths) - Math.min(...r.widths)).toBeLessThanOrEqual(1);
    }
    // the first row is the track of the component cards below (task 54)
    const card = (await page.locator('.ol-components [data-component="HmIP-RF"]').boundingBox())!.width;
    expect(Math.abs(rs[0]!.widths[0]! - card)).toBeLessThanOrEqual(1);
    // the order is the one read: Carrier sense is the last panel, beside another one
    await expect(page.locator(`${GRID} > *`).last().locator('.ol-card-title')).toHaveText('Carrier sense');
    expect(await fitsWindow(page)).toBe(true);
});

test('a Pi\'s seven panels in two columns: the seventh takes its whole row', async ({page, baseURL}) => {
    await pi(page, baseURL!);
    await opened(page, 900);
    await expect(page.locator(`${GRID} > *`)).toHaveCount(7);
    await expect(page.locator(GRID)).toHaveAttribute('data-balanced', '2+2+2+1');
    const rs = await rows(page);
    expect(rs.map((r) => r.n)).toEqual([2, 2, 2, 1]);
    const grid = (await page.locator(GRID).boundingBox())!;
    expect(Math.abs(rs[3]!.widths[0]! - grid.width)).toBeLessThanOrEqual(1);
    expect(await fitsWindow(page)).toBe(true);
});

test('a Pi\'s seven panels in one column: one under the other, as before', async ({page, baseURL}) => {
    await pi(page, baseURL!);
    await opened(page, 560);
    await expect(page.locator(`${GRID} > *`)).toHaveCount(7);
    await expect(page.locator(GRID)).not.toHaveAttribute('data-balanced');
    expect((await rows(page)).map((r) => r.n)).toEqual([1, 1, 1, 1, 1, 1, 1]);
    expect(await fitsWindow(page)).toBe(true);
});

test('the layout follows the window: balanced where one panel would be alone, the plain track again where not', async ({page, baseURL}) => {
    await pi(page, baseURL!);
    await opened(page, 1440);
    await expect(page.locator(GRID)).toHaveAttribute('data-balanced', '3+2+2');
    await page.setViewportSize({width: 900, height: 1000});
    await expect(page.locator(GRID)).toHaveAttribute('data-balanced', '2+2+2+1');
    await page.setViewportSize({width: 560, height: 1000});
    await expect(page.locator(GRID)).not.toHaveAttribute('data-balanced');
    // nothing of the balanced layout is left on the grid or its panels
    expect(await page.locator(GRID).evaluate((g) => [g.style.gridTemplateColumns, ...Array.from(g.children).map((c) => (c as HTMLElement).style.gridColumn)].filter(Boolean))).toEqual([]);
    await page.setViewportSize({width: 1440, height: 1000});
    await expect(page.locator(GRID)).toHaveAttribute('data-balanced', '3+2+2');
});

test('a count that leaves no panel alone keeps the plain track (the system without a temperature sensor: six)', async ({page}) => {
    await opened(page, 1440);
    await expect(page.locator(`${GRID} > *`)).toHaveCount(6);
    await expect(page.locator(GRID)).not.toHaveAttribute('data-balanced');
    expect((await rows(page)).map((r) => r.n)).toEqual([3, 3]);
});
