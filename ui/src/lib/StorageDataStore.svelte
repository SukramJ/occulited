<script lang="ts">
    /*
     * occulited task 161 (the maintainer, 2026-11-24: "it fits there better than in the log
     * settings; it has nothing to do with journald and logging directly"): System → Storage's
     * "History and device values" - occulited's own database file (tasks 194-196, 214, 228, 229),
     * which stood as the History tab of the Log page's settings until then.
     *
     * One choice says when the file is written: immediately (persistent), every 5 min to 24 h
     * (ram-sync) or only at shutdown (ram). The tokens' last use follows the same choice. The
     * choices are a row of buttons of a fixed width, the chosen one marked by colour: nothing
     * changes its size with the state. Applied with Save, together with the two history switches
     * and the file's location; the recorded datapoints below have their own Save.
     */
    import {onMount} from 'svelte';
    import {api, type DataStoreConfig, type HistoryListConfig} from './api';
    import {auth} from './auth.svelte';
    import {dateTime} from './datefmt';
    import {t} from './i18n.svelte';
    import SectionHead from './SectionHead.svelte';
    import Help from './Help.svelte';
    import LocationPicker from './LocationPicker.svelte';
    import {folderError, formatLocation, parseLocation} from './locations';
    import {formatBytes} from './netpanels';
    import {scrollToAnchor} from './anchor';
    import {warnEdge, warnFor} from './systemmenu.svelte';
    import {choiceOf, defaultChoice, settingFor, STORE_CHOICES, type StoreChoice} from './datastore';

    let {active = () => true}: {active?: () => boolean} = $props();

    const admin = $derived(auth.role === 'admin');
    let store = $state<DataStoreConfig | null>(null);
    let storeBusy = $state(false);
    let storeMsg = $state('');
    let storeErr = $state('');
    // the choice in the form; saved with the switches and the location
    let choice = $state<StoreChoice>('1h');
    let snap = '';
    // task 228, phase 4: where the database file is, picked with the location picker - the userfs
    // (a folder inside etc/occulite); task 229: a USB stick takes a snapshot of ram-sync's file (the
    // file itself stays on the userfs); a share never
    let storeLoc = $state('userfs');
    let storeFolder = $state('etc/occulite/data');
    let radioOn = $state(true);
    let systemOn = $state(true);
    const storeOnStick = $derived(storeLoc.startsWith('usb:'));
    const storeLocProblem = $derived(store ? folderError(storeFolder, false, storeLoc === 'userfs' ? 'etc/occulite' : undefined) : '');

    function body() {
        if (!store) return null;
        const l = formatLocation(storeLoc, storeFolder);
        return {...settingFor(choice, store), location: l === store.default_location ? '' : l, radio_history: radioOn, system_history: systemOn};
    }
    function loaded(d: DataStoreConfig) {
        store = d;
        choice = choiceOf(d);
        radioOn = d.radio_history !== false;
        systemOn = d.system_history !== false;
        const p = parseLocation(d.location || d.default_location);
        storeLoc = p?.id ?? 'userfs';
        storeFolder = p?.folder ?? 'etc/occulite/data';
        snap = JSON.stringify(body());
    }
    function pick(c: StoreChoice) {
        // a stick takes ram-sync's snapshot only: an interval
        if (storeOnStick && (c === 'immediately' || c === 'shutdown')) return;
        choice = c;
    }
    function syncLoc() {
        if (storeOnStick && (choice === 'immediately' || choice === 'shutdown')) choice = store ? defaultIntervalChoice(store) : '6h';
    }
    function defaultIntervalChoice(d: DataStoreConfig): StoreChoice {
        const c = defaultChoice(d);
        return c === 'immediately' || c === 'shutdown' ? (d.default_sync_interval as StoreChoice) : c;
    }
    const dirty = $derived(!!store && JSON.stringify(body()) !== snap);

    async function load() {
        try {
            const d = await api.get<DataStoreConfig>('/api/system/v1/datastore');
            // a poll does not overwrite a form being edited
            if (!store || !dirty) loaded(d);
            else store = {...d};
            storeErr = '';
        } catch (e) {
            if (!store) storeErr = (e as Error).message;
        }
    }
    async function save() {
        const b = body();
        if (!b) return;
        storeBusy = true;
        storeErr = '';
        storeMsg = '';
        try {
            loaded(await api.put<DataStoreConfig>('/api/system/v1/datastore', b));
            storeMsg = t('Saved and applied.');
        } catch (e) {
            storeErr = (e as Error).message;
        } finally {
            storeBusy = false;
        }
    }

    // task 195: which datapoints the history records - the built-in list (what the App's cards
    // draw), names added and names removed; applied at once, what was recorded stays readable
    let hist = $state<HistoryListConfig | null>(null);
    let histAdd = $state('');
    let histRemove = $state('');
    let histBusy = $state(false);
    let histMsg = $state('');
    let histErr = $state('');
    const names = (s: string) => s.split(/[\s,]+/).map((x) => x.trim().toUpperCase()).filter(Boolean);
    function histLoaded(h: HistoryListConfig) {
        hist = h;
        histAdd = h.add.join(', ');
        histRemove = h.remove.join(', ');
    }
    async function loadHist() {
        try {
            histLoaded(await api.get<HistoryListConfig>('/api/system/v1/datastore/history'));
        } catch {
            hist = null; // an older daemon: no list
        }
    }
    async function saveHist() {
        histBusy = true;
        histErr = '';
        histMsg = '';
        try {
            histLoaded(await api.put<HistoryListConfig>('/api/system/v1/datastore/history', {add: names(histAdd), remove: names(histRemove)}));
            histMsg = t('Saved and applied.');
        } catch (e) {
            histErr = (e as Error).message;
        } finally {
            histBusy = false;
        }
    }

    onMount(() => {
        void Promise.all([load(), loadHist()]).then(() => scrollToAnchor('datastore'));
        const poll = setInterval(() => active() && !storeBusy && void load(), 30000);
        return () => clearInterval(poll);
    });

    function when(iso: string | null | undefined): string {
        if (!iso) return '—';
        return dateTime(iso, {weekday: 'short', day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit'});
    }
    function choiceLabel(c: StoreChoice): string {
        switch (c) {
            case 'immediately':
                return t('Immediately');
            case 'shutdown':
                return t('Only at shutdown');
        }
        return spanLabel(c);
    }
    function spanLabel(iv: string): string {
        const m = /^(\d+)(min|h|d)$/.exec(iv);
        if (!m) return iv;
        const n = Number(m[1]);
        return m[2] === 'min' ? t('{n} min', {n}) : m[2] === 'h' ? t('{n} h', {n}) : t('{n} d', {n});
    }
    // the persistent mode's deferred writes use the stored interval, or the product's default
    const deferredEvery = $derived(store ? spanLabel(store.sync_interval || store.default_sync_interval) : '');
    // task 213: which hint is shown, and the interval the interval's hint names - the chosen one, or
    // (hidden, for the box's height only) the longest choice
    const risk = $derived(choice === 'immediately' ? 'immediately' : choice === 'shutdown' ? 'shutdown' : 'interval');
    const riskSpan = $derived(risk === 'interval' ? spanLabel(choice) : spanLabel('15min'));
    const shown = $derived(store ? [...STORE_CHOICES, ...(STORE_CHOICES.includes(choice) ? [] : [choice])] : STORE_CHOICES);
</script>

{#if store || storeErr}
    <SectionHead id="datastore" title={t('History and device values')} help={t('The system service keeps the history the Status page and the cards of the App draw, the last value of every device datapoint those cards show, and the last use of the API tokens. On the SD card products they are kept in RAM and written at an interval, which spares the card; the VM and the container products write them as they come.')} />
{/if}
{#if storeErr && !store}<div class="ol-notice error" data-notice="datastore-error">{storeErr}</div>{/if}
{#if store}
    <!-- occulited task 12: the Status page's warnings about the database's copy on a USB stick -->
    <div class="ds ol-warn-edge {warnEdge(['store-target'])}" data-datastore {...warnFor(['store-target'])}>
        <dl class="ds-figures">
            <div><dt>{t('Kept per interface')}</dt><dd class="hmm-mono" data-figure="rows">{t('{n} samples', {n: store.rows_per_series})}</dd></div>
            <div><dt>{t('Location')}</dt><dd class="hmm-mono" data-figure="location">{(store.location || store.default_location).replace(/^userfs:/, 'userfs · ')}</dd></div>
            <div><dt>{t('On the userfs')}</dt><dd class="hmm-mono" data-figure="size">{store.open ? formatBytes(store.size) : '—'}</dd></div>
            {#if store.open}
                <div><dt>{t('Last write')}</dt><dd data-figure="last-sync">{store.last_sync ? when(store.last_sync) : t('none yet')}</dd></div>
            {/if}
            {#if store.open}
                <!-- occulited task 196: what was appended since the file was last written whole; every
                     mode since task 209 -->
                <div><dt>{t('Changes since the full write')}</dt><dd class="hmm-mono" data-figure="delta">{formatBytes(store.delta_size ?? 0)}</dd></div>
                <div><dt>{t('Last full write')}</dt><dd data-figure="last-full">{store.last_full_write ? when(store.last_full_write) : t('none yet')}</dd></div>
            {/if}
            {#if store.kept?.state !== undefined}
                <div><dt>{t('Device values')}</dt><dd class="hmm-mono" data-figure="state">{t('{n} datapoints', {n: String(store.kept.state)})}</dd></div>
            {/if}
            {#if store.open}
                <div><dt>{t('Next write')}</dt><dd data-figure="next-sync">{store.effective === 'ram' ? t('at shutdown') : when(store.next_sync)}</dd></div>
            {/if}
        </dl>
        {#if store.error}
            <p class="ol-warn ds-error">{t('The database could not be opened, the history is in RAM: {reason}', {reason: store.error})}</p>
        {/if}
        {#if store.copy}
            <!-- task 229: the snapshot on the USB stick -->
            <dl class="ds-figures" data-store-copy>
                <div><dt>{t('Copy on the stick {label}', {label: store.copy.label})}</dt><dd data-figure="last-copy">{store.copy.last_copy ? when(store.copy.last_copy) : t('none yet')}</dd></div>
            </dl>
            {#if !store.copy.present}
                <p class="ol-warn ds-error" data-copy-missing>{t('The USB stick {label} is not plugged in: the history stays on the userfs, and the copy goes to the stick once it is back.', {label: store.copy.label})}</p>
            {/if}
            {#if store.copy.last_error}
                <p class="ol-warn ds-error" data-copy-error>{t('The last copy to the USB stick failed: {reason}', {reason: store.copy.last_error})}</p>
            {/if}
            {#if store.copy.loaded}
                <p class="ol-muted" data-copy-loaded>{t('At the start the copy on the stick was newer than the file on the userfs and was loaded ({when}).', {when: when(store.copy.loaded)})}</p>
            {/if}
        {/if}
        {#if store.last_sync_error}
            <p class="ol-warn ds-error">{t('The last write failed: {reason}', {reason: store.last_sync_error})}</p>
        {/if}

        <div class="ds-line" data-setting="datastore-write">
            <span class="ds-label" id="ds-write-label">{t('Write to the system storage')}</span>
            <div class="ol-seg ds-seg" role="group" aria-labelledby="ds-write-label">
                {#each shown as c (c)}
                    <button type="button" aria-pressed={choice === c} disabled={!admin || storeBusy || (storeOnStick && (c === 'immediately' || c === 'shutdown'))} onclick={() => pick(c)} data-choice={c}>{choiceLabel(c)}</button>
                {/each}
            </div><Help>{t('When the history, the device values and the last use of the API tokens go from RAM to the system storage. Settings, names and everything else you configure are not affected: they are always written at once.')}</Help>
        </div>
        <!-- task 213: the three hints share one cell (a grid of one area), the inactive ones hidden, so
             the box keeps the height of the longest whichever step is chosen -->
        <p class="ol-muted ds-note ds-risk" data-ds-risk={risk}>
            {#each ['immediately', 'interval', 'shutdown'] as r (r)}
                <span class:ds-off={r !== risk} aria-hidden={r !== risk} data-risk-text={r}>
                    {#if r === 'immediately'}
                        {t('Every sample, once a minute, and every device value that changes is appended at once, a few hundred bytes each time - the most frequent writes; the whole file is written once a week. The times of values reported again unchanged and the last use of the API tokens are written every {every}. A power cut loses at most those times.', {every: deferredEvery})}
                    {:else if r === 'shutdown'}
                        {t('Nothing is written while the system runs; everything when the system service stops, at every shutdown and reboot - the fewest writes. A power cut loses everything recorded since the system started.')}
                    {:else}
                        {t('What is new is appended every {every} and when the system service stops, at every shutdown and reboot; the whole file is written once a week. A power cut loses up to {every} of history, device values and the last use of the API tokens.', {every: riskSpan})}
                    {/if}
                    {t('Never settings or names: those are always written at once.')}
                    {t('Default of this system: {choice}.', {choice: choiceLabel(defaultChoice(store))})}
                </span>
            {/each}
        </p>

        <!-- occulited task 196: the Status page's two histories can be switched off, each apart -->
        <label class="ds-check" for="ol-ds-radio">
            <input id="ol-ds-radio" type="checkbox" bind:checked={radioOn} disabled={!admin || storeBusy} />
            <span>{t('Record the radio history')}<Help>{t('The duty cycle, carrier sense, connection and event rates of the radio interfaces, one sample a minute for about eight hours, as the Status page draws them. Switched off, the page shows the current values only and nothing of it is written; what was recorded is dropped. The same values can be recorded elsewhere, for example forwarded to a database of your own by an addon.')}</Help></span>
        </label>
        <label class="ds-check" for="ol-ds-system">
            <input id="ol-ds-system" type="checkbox" bind:checked={systemOn} disabled={!admin || storeBusy} />
            <span>{t('Record the system history')}<Help>{t('The load, memory and processor temperature of the system, one sample a minute for about eight hours, as the Status page draws them. Switched off, the page shows the current values only and nothing of it is written; what was recorded is dropped. The same values can be recorded elsewhere, for example forwarded to a database of your own by an addon.')}</Help></span>
        </label>
        <div class="ds-location" data-store-location>
            <span class="ds-label">{t('Where the file is')}<Help>{t('The database file stays on local storage: the system\'s own storage, in a folder inside etc/occulite (the part the system service may write). Never on a network share - the file is mapped into memory and needs locking and fsync that NFS and SMB do not guarantee. A USB stick takes a copy: the file stays on the system storage in RAM, written at an interval, and once a day and when the system service stops a copy goes to the stick; when the system starts with a newer copy on the stick - a new card, say - that copy is loaded.')}</Help></span>
            <LocationPicker use="store" bind:location={storeLoc} bind:folder={storeFolder} disabled={!admin || storeBusy} onchange={syncLoc} />
        </div>
        <p class="ol-muted ds-note">{t('The history is not part of a backup.')}</p>
        <div class="ol-actions">
            <button class="hmm-button primary" data-action="save-datastore" disabled={!admin || storeBusy || !!storeLocProblem || !dirty} onclick={save}>{t('Save')}</button>
        </div>
        {#if storeErr}<div class="ol-notice error" role="alert" data-notice="datastore-save-error">{storeErr}</div>{/if}
        {#if storeMsg}<p class="ol-muted">{storeMsg}</p>{/if}

        {#if hist}
            <div class="ds-history">
                <h3 class="ds-h">{t('Recorded datapoints')}</h3>
                <p class="ol-muted ds-note">{t('The history keeps the last {n} rows of each datapoint the cards of the App draw: a value at most once a minute and only when it moved, a contact, a motion or a key at every change. A device that reports rarely keeps a longer history than one that reports often.', {n: String(hist.rows_per_series)})}</p>
                <dl class="ds-figures">
                    <div><dt>{t('Series')}</dt><dd class="hmm-mono" data-figure="series">{hist.series}</dd></div>
                    <div><dt>{t('Recorded')}</dt><dd class="hmm-mono ds-list" data-figure="datapoints">{Object.keys(hist.datapoints).sort().join(', ')}</dd></div>
                </dl>
                <div class="ds-grid">
                    <label class="ds-field" for="ol-hist-add">
                        <span>{t('Also record')}<Help>{t('Datapoint names, separated by commas, recorded in addition to the list, such as CARBON_DIOXIDE_CONCENTRATION.')}</Help></span>
                        <input id="ol-hist-add" class="hmm-input hmm-mono" bind:value={histAdd} disabled={!admin || histBusy} />
                    </label>
                    <label class="ds-field" for="ol-hist-remove">
                        <span>{t('Do not record')}<Help>{t('Datapoint names of the list that are not recorded. What was recorded stays readable until the ring overwrites it.')}</Help></span>
                        <input id="ol-hist-remove" class="hmm-input hmm-mono" bind:value={histRemove} disabled={!admin || histBusy} />
                    </label>
                </div>
                {#if histErr}<p class="ol-warn ds-error">{histErr}</p>{/if}
                <div class="ol-actions">
                    <button class="hmm-button primary" data-action="save-history" disabled={!admin || histBusy} onclick={saveHist}>{t('Save')}</button>
                </div>
                {#if histMsg}<p class="ol-muted">{histMsg}</p>{/if}
            </div>
        {/if}
    </div>
{/if}

<style>
    .ds { margin: 8px 0 14px; max-width: 60em; }
    .ds-figures { display: flex; flex-wrap: wrap; gap: 6px 28px; margin: 0 0 10px; }
    .ds-figures > div { display: flex; flex-direction: column; gap: 2px; min-width: 0; }
    .ds-figures dt { font-size: var(--hmm-font-size-small); color: var(--hmm-fg-muted); }
    .ds-figures dd { margin: 0; font-weight: 600; }
    .ds-line { display: flex; gap: 6px 12px; align-items: center; flex-wrap: wrap; margin: 12px 0 6px; }
    .ds-label { font-weight: 600; }
    .ds-seg { flex-wrap: wrap; }
    .ds-seg > button { min-width: 4.5em; justify-content: center; text-align: center; }
    /* the chosen one in the accent colour, not in bold: the buttons keep their width */
    .ds-seg > button[aria-pressed='true'] { color: var(--hmm-accent); background: var(--hmm-accent-bg); }
    .ds-note { margin: 6px 0 10px; overflow-wrap: anywhere; }
    .ds-risk { display: grid; }
    .ds-risk > span { grid-area: 1 / 1; }
    .ds-risk > .ds-off { visibility: hidden; }
    .ds-check { display: flex; align-items: center; gap: 6px; margin: 0 0 10px; }
    .ds-location { margin: 4px 0 12px; display: flex; flex-direction: column; gap: 8px; }
    .ds-error { overflow-wrap: anywhere; }
    /* task 195: the history's list below the storage */
    .ds-history { margin-top: 18px; padding-top: 12px; border-top: 1px solid var(--hmm-border-muted); }
    .ds-h { margin: 0 0 8px; font-size: 1em; }
    .ds-list { font-weight: 400; overflow-wrap: anywhere; }
    .ds-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(260px, 100%), 1fr)); gap: 12px 20px; margin-bottom: 10px; }
    .ds-field { display: flex; flex-direction: column; gap: var(--ol-label-gap); }
    .ds-field > span:first-child { font-weight: 600; }
</style>
