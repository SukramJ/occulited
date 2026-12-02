import {describe, expect, it} from 'vitest';
import {problemText, resultHeadline, resultSummary, resultVersion, type UpdateProblem, type UpdateResult} from './updatehealth';

// the words with their values filled in, as the catalogue's English does
const t = (key: string, params: Record<string, string | number> = {}) => key.replace(/\{(\w+)\}/g, (_, k: string) => String(params[k] ?? ''));
const result = (o: Partial<UpdateResult> = {}): UpdateResult => ({started: '2026-12-02T12:00:00Z', checked: '2026-12-02T12:10:00Z', file: 'f.zip', from: '2.1.0-rc.0', target: '2.1.0-rc.1', to: '2.1.0-rc.1', ok: true, problems: [], acknowledged: false, ...o});

describe('the result of an update', () => {
    it('names the version it was to install, or the one that runs when the file did not tell', () => {
        expect(resultVersion(result())).toBe('2.1.0-rc.1');
        expect(resultVersion(result({target: undefined, to: '3.89.14'}))).toBe('3.89.14');
        expect(resultVersion(result({target: '', to: '3.89.14'}))).toBe('3.89.14');
    });

    it('says that it succeeded', () => {
        expect(resultHeadline(result(), t)).toBe('The update to 2.1.0-rc.1 succeeded.');
        expect(resultSummary(result(), t)).toBe('succeeded');
    });

    it('says that it was not installed when the old version still runs, whatever else differs', () => {
        const r = result({ok: false, to: '2.1.0-rc.0', problems: [{code: 'unit-failed', subject: 'rfd'}, {code: 'version', expected: '2.1.0-rc.1', found: '2.1.0-rc.0'}]});
        expect(resultHeadline(r, t)).toBe('The update to 2.1.0-rc.1 was not installed.');
        expect(resultSummary(r, t)).toBe('not installed');
    });

    it('says that something differs, and how much', () => {
        const one = result({ok: false, problems: [{code: 'addon-inactive', subject: 'hmm'}]});
        expect(resultHeadline(one, t)).toBe('The update to 2.1.0-rc.1 is installed, but something differs from before:');
        expect(resultSummary(one, t)).toBe('1 difference');
        expect(resultSummary(result({ok: false, problems: [{code: 'addon-inactive', subject: 'hmm'}, {code: 'config-changed', subject: '/etc/config/ids'}]}), t)).toBe('2 differences');
    });
});

describe('a problem in words', () => {
    const cases: [UpdateProblem, string][] = [
        [{code: 'version', expected: '2.1.0-rc.1', found: '2.1.0-rc.0'}, 'The system runs 2.1.0-rc.0, not 2.1.0-rc.1: the update was not installed. The recovery system\'s messages are in the log.'],
        [{code: 'boot-version', expected: '2.1.0-rc.1', found: '2.1.0-rc.0'}, 'The boot partition carries 2.1.0-rc.0, the system runs 2.1.0-rc.1: the update was written only in part.'],
        [{code: 'addon-missing', subject: 'redmatic'}, 'The addon redmatic is no longer installed.'],
        [{code: 'addon-inactive', subject: 'hmm'}, 'The addon hmm ran before the update and does not run now.'],
        [{code: 'config-changed', subject: '/etc/config/rfd.conf'}, '/etc/config/rfd.conf has changed.'],
        [{code: 'config-missing', subject: '/etc/config/ids'}, '/etc/config/ids is gone.'],
        [{code: 'unit-failed', subject: 'rfd'}, 'The service rfd has failed.'],
        [{code: 'root-writable'}, 'The system partition is mounted writable.'],
    ];
    for (const [p, text] of cases) it(p.code, () => expect(problemText(p, t)).toBe(text));

    it('a code this page does not know is shown as it is', () => {
        expect(problemText({code: 'something-new', subject: 'x'}, t)).toBe('something-new x');
        expect(problemText({code: 'something-new'}, t)).toBe('something-new');
    });
});
