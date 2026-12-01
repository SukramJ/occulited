import {describe, expect, it} from 'vitest';
import {DATASTORE_PATH, settingsParam} from './logpage';

describe('the Log settings link', () => {
    it('opens the sheet on a tab it has, and nothing else', () => {
        expect(settingsParam('journal')).toBe('journal');
        expect(settingsParam('levels')).toBe('levels');
        // occulited task 161: the old History tab's link is sent to System → Storage
        expect(settingsParam('history')).toBe('history');
        expect(DATASTORE_PATH).toBe('/system/storage#datastore');
        for (const raw of [null, undefined, '', 'Journal', 'gear', '1']) expect(settingsParam(raw)).toBeNull();
    });
});
