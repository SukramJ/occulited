import {describe, expect, it} from 'vitest';
import {runBackup, type BackupTarget} from './backupfirst';

const target = (id: string, at: string, more: Partial<BackupTarget> = {}): BackupTarget => ({id, name: id.toUpperCase(), enabled: true, state: {state: 'ok'}, last_backup: at ? {at, ok: true} : undefined, ...more});

/** an API whose targets answer the given lists in turn (the last one stays) */
function fake(lists: BackupTarget[][]) {
    let i = 0;
    const calls: string[] = [];
    return {
        calls,
        api: {
            targets: async () => {
                calls.push('targets');
                return lists[Math.min(i++, lists.length - 1)]!;
            },
            run: async () => {
                calls.push('run');
            },
        },
    };
}
const fast = {sleep: async () => {}};

describe('runBackup (occulited task 225)', () => {
    it('backs up to every enabled target and waits until each has a new backup', async () => {
        const f = fake([
            [target('usb', 't0'), target('nas', ''), target('off', 't0', {enabled: false})],
            [target('usb', 't0', {state: {state: 'running'}}), target('nas', '')],
            [target('usb', 't1'), target('nas', '', {state: {state: 'running'}})],
            [target('usb', 't1'), target('nas', 't1')],
        ]);
        let started: string[] = [];
        const r = await runBackup(f.api, (n) => (started = n), fast);
        expect(r).toEqual({ok: true, targets: ['USB', 'NAS']});
        expect(started).toEqual(['USB', 'NAS']);
        expect(f.calls).toEqual(['targets', 'run', 'targets', 'targets', 'targets']);
    });
    it('goes on when one target holds it and another failed', async () => {
        const f = fake([[target('usb', 't0'), target('nas', 't0')], [target('usb', 't1'), target('nas', 't1', {last_backup: {at: 't1', ok: false, error: 'full'}})]]);
        expect(await runBackup(f.api, () => {}, fast)).toEqual({ok: true, targets: ['USB']});
    });
    it('fails when no target holds it', async () => {
        const f = fake([[target('usb', 't0')], [target('usb', 't1', {last_backup: {at: 't1', ok: false}})]]);
        expect(await runBackup(f.api, () => {}, fast)).toEqual({ok: false, reason: 'failed', targets: ['USB']});
    });
    it('refuses without an enabled target, and while a backup runs, without starting one', async () => {
        let f = fake([[target('usb', 't0', {enabled: false})]]);
        expect(await runBackup(f.api, () => {}, fast)).toEqual({ok: false, reason: 'none', targets: []});
        expect(f.calls).not.toContain('run');
        f = fake([[target('usb', 't0', {state: {state: 'running'}})]]);
        expect(await runBackup(f.api, () => {}, fast)).toEqual({ok: false, reason: 'running', targets: ['USB']});
        expect(f.calls).not.toContain('run');
    });
    it('gives up after the wait', async () => {
        let t = 0;
        const f = fake([[target('usb', 't0')], [target('usb', 't0', {state: {state: 'running'}})]]);
        const r = await runBackup(f.api, () => {}, {waitMs: 10_000, sleep: async (ms) => void (t += ms), now: () => t});
        expect(r).toEqual({ok: false, reason: 'timeout', targets: []});
    });
});
