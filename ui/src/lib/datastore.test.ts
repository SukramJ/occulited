import {describe, expect, it} from 'vitest';
import {choiceOf, defaultChoice, settingFor, STORE_CHOICES} from './datastore';

// occulited task 161: the one choice and the stored setting
const sd = {mode: '', sync_interval: '', default_mode: 'ram-sync' as const, default_sync_interval: '6h'};
const ova = {mode: '', sync_interval: '', default_mode: 'persistent' as const, default_sync_interval: '1h'};

describe('the data store choice', () => {
    it('lists the steps the maintainer chose, in order', () => {
        expect(STORE_CHOICES).toEqual(['immediately', '5min', '15min', '1h', '6h', '24h', 'shutdown']);
    });
    it('maps the existing settings to the same choice', () => {
        expect(choiceOf(sd)).toBe('6h');
        expect(choiceOf(ova)).toBe('immediately');
        expect(choiceOf({...sd, mode: 'persistent', sync_interval: '15min'})).toBe('immediately');
        expect(choiceOf({...sd, mode: 'ram'})).toBe('shutdown');
        expect(choiceOf({...sd, mode: 'ram-sync', sync_interval: '1h'})).toBe('1h');
        expect(choiceOf({...ova, mode: 'ram-sync'})).toBe('1h');
        expect(choiceOf({...sd, sync_interval: '30min'})).toBe('30min');
        expect(defaultChoice(sd)).toBe('6h');
        expect(defaultChoice(ova)).toBe('immediately');
    });
    it('stores the default as the empty setting, the others as mode and interval', () => {
        expect(settingFor('6h', sd)).toEqual({mode: '', sync_interval: ''});
        expect(settingFor('1h', sd)).toEqual({mode: 'ram-sync', sync_interval: '1h'});
        expect(settingFor('5min', sd)).toEqual({mode: 'ram-sync', sync_interval: '5min'});
        expect(settingFor('immediately', sd)).toEqual({mode: 'persistent', sync_interval: ''});
        expect(settingFor('shutdown', sd)).toEqual({mode: 'ram', sync_interval: ''});
        expect(settingFor('immediately', ova)).toEqual({mode: '', sync_interval: ''});
        expect(settingFor('1h', ova)).toEqual({mode: 'ram-sync', sync_interval: '1h'});
        // persistent's own interval for its deferred writes stays while the choice stays
        expect(settingFor('immediately', {...ova, mode: 'persistent', sync_interval: '15min'})).toEqual({mode: '', sync_interval: '15min'});
        expect(settingFor('immediately', {...sd, mode: 'persistent', sync_interval: '15min'})).toEqual({mode: 'persistent', sync_interval: '15min'});
    });
});
