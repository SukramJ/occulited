import type {Page} from '@playwright/test';

// occulited task 225: the install backs up first, to every enabled target, and waits until each
// holds a new backup. The stub's targets never change; this makes them answer as the system does
// for this page alone: after POST /backup/run every enabled target's last backup is the new one.
// `fail` makes that backup a failed one. Returns the order of the backup runs and the installs.
export async function backupRuns(page: Page, opts: {fail?: boolean} = {}): Promise<string[]> {
    const order: string[] = [];
    let ranAt = '';
    await page.route('**/api/system/v1/backup/targets', async (route) => {
        if (route.request().method() !== 'GET') return route.fallback();
        const response = await route.fetch();
        const j = await response.json();
        if (ranAt) {
            for (const x of j.targets ?? []) {
                if (x.enabled) x.last_backup = {...(x.last_backup ?? {}), at: ranAt, ok: !opts.fail, state: 'writable', error: opts.fail ? 'no space left on device' : undefined};
            }
        }
        await route.fulfill({response, json: j});
    });
    await page.route('**/api/system/v1/backup/run', async (route) => {
        order.push('backup');
        ranAt = new Date().toISOString();
        await route.fulfill({status: 202, json: {started: true, instance: 'all'}});
    });
    await page.route('**/api/system/v1/system-update/install', (route) => {
        order.push('install');
        return route.fallback();
    });
    return order;
}

/**
 * For a spec about the install itself: no backup target is enabled, so the install question's
 * "back up first" is off and the install starts at once, as it did before task 225.
 */
export async function noBackupTarget(page: Page): Promise<void> {
    await page.route('**/api/system/v1/backup/targets', async (route) => {
        if (route.request().method() !== 'GET') return route.fallback();
        // route.fetch runs outside the browser: a page on another name than the loopback is asked there
        const response = await route.fetch({url: route.request().url().replace(/\/\/[^/:]+:/, '//127.0.0.1:')});
        const j = await response.json();
        for (const x of j.targets ?? []) x.enabled = false;
        await route.fulfill({response, json: j});
    });
}
