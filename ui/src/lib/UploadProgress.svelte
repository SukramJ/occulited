<script lang="ts">
    /*
     * occulited task 216 (the maintainer, 2026-12-03: "es gibt keine progress bar beim upload"): a
     * file's way to the system - the bar, the MB sent of the total with the percent, the rate and the
     * time left - and, once the last byte is out, the server's check as a phase of its own (the bar
     * full and dimmed, "Checking the file…"), since the check of an image takes minutes.
     *
     * The slot is one line high whether it shows the bar, `idle` (a hint the bar takes the place of)
     * or nothing, so the page does not move when an upload starts or ends.
     */
    import type {Snippet} from 'svelte';
    import {t} from './i18n.svelte';
    import {mbNum, rateText, secondsLeft, uploadPercent, type UploadState} from './upload';

    interface Props {
        /** the upload's state, null when none runs */
        upload: UploadState | null;
        /** what the line shows without an upload (a hint); empty when nothing */
        idle?: Snippet;
        /** the text of the check phase */
        checking?: string;
        /** a `data-upload-progress` handle for the tests */
        id?: string;
    }
    let {upload, idle, checking = '', id = ''}: Props = $props();

    const pct = $derived(upload ? uploadPercent(upload) : null);
    function leftText(s: UploadState): string {
        const n = secondsLeft(s);
        if (n === null) return '';
        return n >= 90 ? t('{n} min left', {n: Math.round(n / 60)}) : t('{n} s left', {n});
    }
    function figures(s: UploadState): string {
        const sent = s.total > 0 ? `${mbNum(s.loaded)} / ${mbNum(s.total)} MB · ${pct} %` : `${mbNum(s.loaded)} MB`;
        const rate = s.rate > 0 ? ` · ${rateText(s.rate)}` : '';
        const left = leftText(s);
        return sent + rate + (left ? ` · ${left}` : '');
    }
</script>

<div class="ol-upslot" data-upload-slot={id || undefined}>
    {#if upload}
        <div class="ol-upprog" role="status" data-upload-progress={upload.phase}>
            <div class="ol-upprog-bar" role="progressbar" aria-label={upload.phase === 'checking' ? t('Check') : t('Upload')} aria-valuemin={0} aria-valuemax={100} aria-valuenow={upload.phase === 'checking' ? undefined : (pct ?? undefined)}><span class:checking={upload.phase === 'checking'} style:width={`${upload.phase === 'checking' ? 100 : (pct ?? 0)}%`}></span></div>
            <span class="ol-upprog-text" data-upload-figures>{upload.phase === 'checking' ? checking || t('Checking the file…') : figures(upload)}</span>
        </div>
    {:else if idle}
        {@render idle()}
    {/if}
</div>

<style>
    /* one line, always: the bar beside its figures, the figures cut with an ellipsis on a phone */
    .ol-upslot { flex: 1 1 auto; width: 100%; min-height: 1.6em; display: flex; align-items: center; min-width: 0; }
    .ol-upprog { flex: 1 1 auto; display: flex; align-items: center; gap: 10px; min-width: 0; }
    .ol-upprog-bar { flex: 1 1 60px; min-width: 60px; height: 8px; border-radius: 4px; background: var(--hmm-border); overflow: hidden; }
    .ol-upprog-bar span { display: block; height: 100%; background: var(--hmm-accent); transition: width 0.3s ease; }
    .ol-upprog-bar span.checking { opacity: 0.6; animation: ol-uppulse 1.6s ease-in-out infinite; }
    .ol-upprog-text { flex: 0 1 22em; text-align: right; font-size: var(--hmm-font-size-small); font-variant-numeric: tabular-nums; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
    @keyframes ol-uppulse { 50% { opacity: 0.35; } }
    @media (prefers-reduced-motion: reduce) { .ol-upprog-bar span { transition: none; } .ol-upprog-bar span.checking { animation: none; } }
</style>
