import {expect, test} from './fixtures';

// occulited task 196: a history switched off - its cards show the current values only (no charts,
// no peaks) and a hint per group says where it is switched and that it can be recorded elsewhere.
// Both on: memory, load, temperature, duty cycle, carrier sense and the events draw charts.
for (const off of ['system', 'radio', 'both'] as const) {
    test(`the ${off === 'both' ? 'radio and the system' : off} history switched off`, async ({page, baseURL}) => {
        await page.goto('/');
        await expect(page.locator('.ol-card .chart svg').first()).toBeVisible();
        await expect(page.locator('[data-history-off]')).toHaveCount(0);
        await page.context().addCookies([{name: 'stub-history-off', value: off, url: baseURL!}]);
        await page.goto('/');
        await expect(page.locator('[data-load-now]')).toBeVisible();
        const sys = page.locator('[data-history-off="system"]');
        const radio = page.locator('[data-history-off="radio"]');
        const loadChart = page.locator('[data-load-card] .chart svg');
        const dutyGauge = page.locator('.ol-card', {hasText: 'Duty cycle'}).first();
        if (off !== 'radio') {
            await expect(sys).toContainText("The system's history is switched off");
            await expect(sys.getByRole('link', {name: 'Change'})).toHaveAttribute('href', '/system/log?settings=history');
            await expect(loadChart).toHaveCount(0);
            await expect(page.locator('.load-peak')).toHaveCount(0);
        } else {
            await expect(sys).toHaveCount(0);
            await expect(loadChart).toHaveCount(1);
        }
        if (off !== 'system') {
            await expect(radio).toContainText("The radio's history is switched off");
            await expect(dutyGauge.locator('.chart svg')).toHaveCount(0);
        } else {
            await expect(radio).toHaveCount(0);
            await expect(dutyGauge.locator('.chart svg')).toHaveCount(1);
        }
    });
}
