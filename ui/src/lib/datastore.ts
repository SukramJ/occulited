// occulited task 161: the data store's one choice - when occulited's database file is written - and
// the stored setting it stands for (mode + interval, as occulited.json and the API keep them).
// Pure, so vitest runs it.
//
//   immediately        persistent (every round and every changed value at once)
//   5min … 24h         ram-sync at that interval
//   shutdown           ram: written at a clean stop only
//
// The maintainer, 2026-11-24: the existing settings map to the same choice - persistent to
// immediately, ram to only at shutdown, an interval to itself. An interval set by hand outside the
// list (30min, 2h) stays a choice of its own.

export type StoreChoice = 'immediately' | 'shutdown' | string;

/** the choices in their order on the page */
export const STORE_CHOICES: StoreChoice[] = ['immediately', '5min', '15min', '1h', '6h', '24h', 'shutdown'];

/** the four fields of GET /datastore the choice is made of */
type Setting = {mode: string; sync_interval: string; default_mode: string; default_sync_interval: string};

function choiceFor(mode: string, interval: string): StoreChoice {
    if (mode === 'persistent') return 'immediately';
    if (mode === 'ram') return 'shutdown';
    return interval;
}

/** the choice the stored setting stands for */
export function choiceOf(d: Setting): StoreChoice {
    return choiceFor(d.mode || d.default_mode, d.sync_interval || d.default_sync_interval);
}

/** the product's default as a choice */
export function defaultChoice(d: Setting): StoreChoice {
    return choiceFor(d.default_mode, d.default_sync_interval);
}

/**
 * The setting to store for a choice: the product's default is stored as the empty setting, as
 * before; only at shutdown keeps no interval, immediately keeps the one stored for persistent's
 * deferred writes (none: the product's default).
 */
export function settingFor(c: StoreChoice, d: Setting): {mode: string; sync_interval: string} {
    // persistent's interval for its deferred writes, as stored: kept while the choice stays
    const kept = (d.mode || d.default_mode) === 'persistent' ? d.sync_interval : '';
    if (c === defaultChoice(d)) return {mode: '', sync_interval: c === 'immediately' ? kept : ''};
    if (c === 'immediately') return {mode: 'persistent', sync_interval: kept};
    if (c === 'shutdown') return {mode: 'ram', sync_interval: ''};
    return {mode: 'ram-sync', sync_interval: c};
}
