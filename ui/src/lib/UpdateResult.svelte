<script lang="ts">
    /**
     * The result of the last system update (openccu-lite task 532): occulited wrote down before
     * the reboot what the update was to install and how the system looked, and held the system
     * against that at the first start after it. "The update to X succeeded" or what differs,
     * until it is acknowledged; and the history of the updates behind a disclosure.
     *
     * The notice is the shell's ol-notice (the error border when something differs); its button
     * sits on the headline's line and keeps its place whatever the headline says.
     */
    import {api} from './api';
    import {dateTime} from './datefmt';
    import {t} from './i18n.svelte';
    import {link} from './router.svelte';
    import {problemText, resultHeadline, resultSummary, resultVersion, type UpdateHealth, type UpdateResult} from './updatehealth';

    let {health, onchanged}: {health: UpdateHealth | null; onchanged: () => void | Promise<void>} = $props();

    const latest = $derived(health?.latest && !health.latest.acknowledged ? health.latest : null);
    let acking = $state(false);
    async function acknowledge() {
        acking = true;
        try {
            await api.post('/api/system/v1/system-update/history/ack');
        } catch {
            /* the next poll shows what the system has */
        } finally {
            acking = false;
            await onchanged();
        }
    }

    // the history is asked for when it is opened, and again after an acknowledgement
    let history = $state<UpdateResult[] | null>(null);
    let open = $state(false);
    async function loadHistory() {
        try {
            history = (await api.get<{history: UpdateResult[]}>('/api/system/v1/system-update/history')).history;
        } catch {
            history = [];
        }
    }
    $effect(() => {
        // a new result (or its acknowledgement) while the list is open
        void health?.latest?.checked;
        void health?.latest?.acknowledged;
        if (open) void loadHistory();
    });
</script>

{#if latest}
    <div class="ol-notice ol-updresult" class:error={!latest.ok} role="status" data-update-result={latest.ok ? 'ok' : 'problems'}>
        <div class="ol-updresult-head">
            <strong class="ol-updresult-text" data-update-result-headline>{resultHeadline(latest, t)}</strong>
            <button type="button" class="hmm-button" disabled={acking} onclick={acknowledge} data-update-result-ack>{t('OK')}</button>
        </div>
        {#if !latest.ok}
            <ul class="ol-updresult-list" data-update-result-problems>
                {#each latest.problems as p (p.code + (p.subject ?? ''))}
                    <li>{problemText(p, t)}{#if p.code === 'version'}{' '}<a href="/system/log?tag=recovery" use:link>{t('Log')}</a>{/if}</li>
                {/each}
            </ul>
        {/if}
        <div class="ol-muted">{t('Checked {when}: the version, the addons, the configuration, the services.', {when: dateTime(latest.checked)})}{#if latest.from && latest.from !== resultVersion(latest)}{' '}{t('Before: {v}.', {v: latest.from})}{/if}</div>
    </div>
{:else if health?.pending}
    <div class="ol-notice" role="status" data-update-result="pending">{t('An update was installed. It is checked a few minutes after the start: the version, the addons, the configuration, the services.')}</div>
{/if}
{#if health?.latest}
    <details class="ol-updhistory" bind:open ontoggle={() => { if (open) void loadHistory(); }} data-update-history>
        <summary>{t('Update history')}</summary>
        {#if history === null}
            <div class="ol-muted">{t('Loading…')}</div>
        {:else}
            <table class="ol-table ol-updhistory-table">
                <tbody>
                    {#each history as r (r.started + ' ' + r.checked)}
                        <tr data-update-history-row={r.ok ? 'ok' : 'problems'}>
                            <td class="ol-updhistory-when">{dateTime(r.checked)}</td>
                            <td class="hmm-mono">{r.from} → {r.to}</td>
                            <td class:ol-warn={!r.ok} title={r.ok ? '' : r.problems.map((p) => problemText(p, t)).join(' ')}>{resultSummary(r, t)}</td>
                        </tr>
                    {/each}
                </tbody>
            </table>
        {/if}
    </details>
{/if}

<style>
    .ol-updresult-head { display: flex; align-items: flex-start; gap: 6px 12px; }
    .ol-updresult-text { flex: 1 1 auto; min-width: 0; }
    .ol-updresult-head .hmm-button { flex: 0 0 auto; }
    .ol-updresult-list { margin: 6px 0; padding-left: 20px; }
    .ol-updhistory { margin-bottom: 10px; }
    .ol-updhistory summary { cursor: pointer; color: var(--hmm-accent); }
    .ol-updhistory-table { margin-top: 6px; width: auto; }
    .ol-updhistory-table td { padding: 2px 14px 2px 0; vertical-align: top; }
    .ol-updhistory-when { white-space: nowrap; }
</style>
