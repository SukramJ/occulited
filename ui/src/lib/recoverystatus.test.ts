import {describe, expect, it} from 'vitest';
import {CREEP_CAP, installView, isLogAnswer, logText, monotonic, parseUpdate, recoveryOf, stepId} from './recoverystatus';

const u = (x: Record<string, unknown>) => parseUpdate({running: true, phase: 'prepare', ...x})!;

describe("the recovery system's 503", () => {
    it('is the recovery with the update object, an older one without, and nothing else', () => {
        const body = {error: 'updating', recovery: true, update: {running: true, phase: 'install', step: 5, steps: 5, flashing: 'rootfs', written: 10, total: 20, log_bytes: 99}};
        expect(recoveryOf(503, body)).toEqual({recovery: true, update: {running: true, phase: 'install', step: 5, steps: 5, flashing: 'rootfs', written: 10, total: 20, logBytes: 99}});
        expect(recoveryOf(503, {error: 'updating', message: 'old recovery'})).toEqual({recovery: true, update: null});
        expect(recoveryOf(503, {error: 'starting'})).toBeNull();
        expect(recoveryOf(200, {uptime_s: 3})).toBeNull();
        expect(recoveryOf(null, null)).toBeNull();
    });

    it('takes nothing it cannot trust from the object', () => {
        expect(parseUpdate(null)).toBeNull();
        expect(parseUpdate('x')).toBeNull();
        expect(parseUpdate({phase: 'hacking'})).toBeNull();
        expect(u({step: 9, steps: 7})).toEqual({running: true, phase: 'prepare'});
        expect(u({step: 0, steps: 7})).toEqual({running: true, phase: 'prepare'});
        expect(u({step: 1.5, steps: 7})).toEqual({running: true, phase: 'prepare'});
        expect(u({step: '3', steps: 7})).toEqual({running: true, phase: 'prepare'});
        expect(u({flashing: '<img src=x>'})).toEqual({running: true, phase: 'prepare'});
        expect(u({written: 5, total: 10})).toEqual({running: true, phase: 'prepare'});
        expect(u({flashing: 'rootfs', written: 50, total: 10})).toMatchObject({written: 10, total: 10});
        expect(u({flashing: 'rootfs', written: -1, total: 10})).toEqual({running: true, phase: 'prepare', flashing: 'rootfs'});
        expect(u({log_bytes: -3})).toEqual({running: true, phase: 'prepare'});
        expect(u({running: 'yes'}).running).toBe(false);
    });

    // openccu-lite task 534: a write that did not finish, the retry, the recovery waiting on its page
    it('reads a failed write and the waiting, and nothing it cannot trust of them', () => {
        expect(u({write_failed: {failures: 1, partition: 'rootfs'}})).toEqual({running: true, phase: 'prepare', writeFailed: {failures: 1, partition: 'rootfs'}});
        expect(parseUpdate({running: false, phase: 'failed', waiting: true, write_failed: {failures: 2, partition: 'bootfs'}})).toEqual({running: false, phase: 'failed', waiting: true, writeFailed: {failures: 2, partition: 'bootfs'}});
        expect(u({write_failed: {failures: 0, partition: 'rootfs'}})).toEqual({running: true, phase: 'prepare'});
        expect(u({write_failed: {failures: 1, partition: '<b>'}})).toEqual({running: true, phase: 'prepare'});
        expect(u({write_failed: 'rootfs'})).toEqual({running: true, phase: 'prepare'});
        expect(u({waiting: 'yes'})).toEqual({running: true, phase: 'prepare'});
        const v = installView(parseUpdate({running: false, phase: 'failed', waiting: true})!);
        expect(v.key).toBe('waiting');
        expect(v.failed).toBe(true);
        expect(installView(parseUpdate({running: false, phase: 'failed'})!).key).toBe('failed');
    });
});

describe('the install bar', () => {
    it('weighs the steps by their measured lengths: the unpacking, the check and the flash are nearly all', () => {
        const at = (x: Record<string, unknown>) => installView(u(x)).fraction;
        expect(at({phase: 'starting'})).toBe(0);
        expect(at({step: 1, steps: 6})).toBe(0);
        expect(at({step: 4, steps: 6})).toBeCloseTo(7 / 334, 3);
        expect(at({step: 5, steps: 6})).toBeCloseTo(126 / 334, 3);
        expect(at({phase: 'install', step: 1, steps: 5})).toBeCloseTo(179.5 / 334, 3);
        expect(at({phase: 'install', step: 5, steps: 5})).toBeCloseTo(180.5 / 334, 3);
    });

    it('six prepare steps, none of them the storage benchmark (openccu-lite task 529)', () => {
        const keys = [1, 2, 3, 4, 5, 6].map((step) => installView(u({step, steps: 6})).key);
        expect(keys).toEqual(['p1', 'p2', 'p3', 'p5', 'p6', 'p7']);
    });

    it('a recovery from before task 529 counts seven: its fourth step is the benchmark, the bar weighs it', () => {
        const at = (x: Record<string, unknown>) => installView(u(x));
        expect(at({step: 4, steps: 7})).toMatchObject({step: 4, steps: 12, key: 'p4'});
        expect(at({step: 4, steps: 7}).fraction).toBeCloseTo(7 / 362, 3);
        expect(at({step: 5, steps: 7})).toMatchObject({key: 'p5'});
        expect(at({step: 5, steps: 7}).fraction).toBeCloseTo(35 / 362, 3);
        expect(at({step: 6, steps: 7}).fraction).toBeCloseTo(154 / 362, 3);
        expect(at({step: 7, steps: 7})).toMatchObject({step: 7, key: 'p7'});
    });

    it('a streamed install (openccu-lite task 530): nothing unpacked, the check is the long prepare step', () => {
        const at = (x: Record<string, unknown>) => installView(u({stream: true, ...x}));
        // 1 + 13 + 1 + 1 + 96 + 0.5 prepare, 1.5 install, 122 + 25 for the partitions
        const total = 112.5 + 1.5 + 147;
        expect(at({step: 4, steps: 6})).toMatchObject({step: 4, steps: 11, key: 'p5s'});
        expect(at({step: 5, steps: 6})).toMatchObject({step: 5, key: 'p6'});
        expect(at({step: 5, steps: 6}).fraction).toBeCloseTo(16 / total, 3);
        expect(at({step: 6, steps: 6}).fraction).toBeCloseTo(112 / total, 3);
    });

    it('a streamed install writes the system partition in step 3 and the boot partition in step 4', () => {
        const at = (x: Record<string, unknown>) => installView(u({stream: true, phase: 'install', steps: 5, ...x}));
        const total = 112.5 + 1.5 + 147;
        const root = at({step: 3, flashing: 'rootfs', written: 1, total: 2});
        expect(root).toMatchObject({step: 9, steps: 11, key: 'rootfs', flashPercent: 50});
        expect(root.fraction).toBeCloseTo((112.5 + 0.75 + 122 / 2) / total, 3);
        const boot = at({step: 4, flashing: 'bootfs', written: 1, total: 4});
        expect(boot).toMatchObject({step: 10, key: 'bootfs', flashPercent: 25});
        expect(boot.fraction).toBeCloseTo((112.5 + 1 + 122 + 25 / 4) / total, 3);
        // the bar goes on from the one to the other, and the last step has nothing left to write
        expect(boot.fraction).toBeGreaterThan(at({step: 3, flashing: 'rootfs', written: 2, total: 2}).fraction);
        expect(at({step: 5})).toMatchObject({step: 11, key: 'check'});
        expect(at({step: 5}).fraction).toBeCloseTo((112.5 + 1 + 147) / total, 3);
        // before the write of step 3 starts: its checks, nothing of the partitions yet
        expect(at({step: 3}).fraction).toBeCloseTo(113 / total, 3);
    });

    it('takes the stream flag only as true', () => {
        expect(parseUpdate({running: true, phase: 'prepare', stream: true})).toEqual({running: true, phase: 'prepare', stream: true});
        expect(parseUpdate({running: true, phase: 'prepare', stream: 'yes'})).toEqual({running: true, phase: 'prepare'});
        expect(parseUpdate({running: true, phase: 'prepare', stream: false})).toEqual({running: true, phase: 'prepare'});
    });

    it('is real inside the flash steps: bytes on the card', () => {
        const boot = installView(u({phase: 'install', step: 5, steps: 5, flashing: 'bootfs', written: 50, total: 100}));
        expect(boot.key).toBe('bootfs');
        expect(boot.flashPercent).toBe(50);
        expect(boot.fraction).toBeCloseTo((181 + 10) / 334, 3);
        const root = installView(u({phase: 'install', step: 5, steps: 5, flashing: 'rootfs', written: 3, total: 4}));
        expect(root.key).toBe('rootfs');
        expect(root.flashPercent).toBe(75);
        expect(root.fraction).toBeCloseTo((201 + 133 * 0.75) / 334, 3);
        expect(installView(u({phase: 'install', step: 5, steps: 5, flashing: 'rootfs', written: 4, total: 4})).fraction).toBeCloseTo(1, 5);
    });

    it('a partition without figures: the step, no percentage', () => {
        const v = installView(u({phase: 'install', step: 5, steps: 5, flashing: 'mmcblk0p2'}));
        expect(v.key).toBe('rootfs');
        expect(v.flashPercent).toBeNull();
    });

    it('creeps inside a step without figures, never past its cap', () => {
        const x = u({step: 4, steps: 6});
        const start = installView(x, 0).fraction;
        const half = installView(x, 60).fraction;
        const long = installView(x, 10_000).fraction;
        expect(half).toBeGreaterThan(start);
        expect(long).toBeCloseTo((7 + 119 * CREEP_CAP) / 334, 3);
        expect(long).toBeLessThan(installView(u({step: 5, steps: 6})).fraction);
    });

    it('done is full; failed keeps where it stood and says so', () => {
        expect(installView(u({phase: 'done'}))).toMatchObject({fraction: 1, done: true, key: 'done'});
        const f = installView(u({phase: 'failed', step: 5, steps: 6}));
        expect(f).toMatchObject({failed: true, key: 'failed'});
        expect(f.fraction).toBeCloseTo(126 / 334, 3);
    });

    it('the overall step counts both phases: 11 in all', () => {
        expect(installView(u({step: 3, steps: 6}))).toMatchObject({step: 3, steps: 11, key: 'p3'});
        expect(installView(u({phase: 'install', step: 2, steps: 5}))).toMatchObject({step: 8, steps: 11, key: 'check'});
        expect(installView(u({phase: 'starting'}))).toMatchObject({step: null, key: 'starting'});
    });

    it('never goes back, and a new step is a new step', () => {
        expect(monotonic(0.5, 0.4)).toBe(0.5);
        expect(monotonic(0.5, 0.6)).toBe(0.6);
        expect(stepId(u({step: 4, steps: 6}))).not.toBe(stepId(u({step: 5, steps: 6})));
        expect(stepId(u({phase: 'install', step: 5, steps: 5, flashing: 'bootfs'}))).not.toBe(stepId(u({phase: 'install', step: 5, steps: 5, flashing: 'rootfs'})));
        expect(stepId(null)).toBe('');
    });
});

describe('the raw output (Details)', () => {
    it("is the recovery's text log, not the system's page or the redirect to the menu", () => {
        expect(isLogAnswer(200, 'text/plain', false)).toBe(true);
        expect(isLogAnswer(206, 'text/plain; charset=utf-8', false)).toBe(true);
        expect(isLogAnswer(200, 'text/html; charset=utf-8', false)).toBe(false);
        expect(isLogAnswer(200, 'text/plain', true)).toBe(false);
        expect(isLogAnswer(404, 'text/plain', false)).toBe(false);
        expect(isLogAnswer(200, null, false)).toBe(false);
    });

    it('turns the HTML line ends into lines and drops other tags', () => {
        expect(logText('Starting firmware update:<br/>\n[1/6] Checking... OK<br>\n[2/6] x<b>y</b> &lt;3 &amp;')).toBe('Starting firmware update:\n[1/6] Checking... OK\n[2/6] xy <3 &');
        expect(logText('a\r\n\n\n\nb')).toBe('a\n\nb');
    });
});
