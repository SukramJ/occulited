<script lang="ts">
    /*
     * occulited task 219 (the maintainer, 2026-12-04): the Hardware page's section for a virtual
     * machine - the hypervisor, and on KVM/QEMU the QEMU guest agent: running, not running, or the
     * VM has no guest agent channel (the unit's condition skipped it), with how to switch the
     * channel on (GET /api/system/v1/hardware/hypervisor). Read-only. Hidden on bare metal and in
     * a container.
     */
    import {onMount} from 'svelte';
    import {pageLife} from '../lib/pagelife.svelte';
    import {api} from '../lib/api';
    import {t} from '../lib/i18n.svelte';
    import Help from '../lib/Help.svelte';

    type AgentState = 'running' | 'not-running' | 'no-channel' | 'not-installed';

    interface HypervisorView {
        available: boolean;
        reason?: string;
        id?: string;
        name?: string;
        vendor?: string;
        product?: string;
        agent?: {
            state: AgentState;
            channel: boolean;
            active_state?: string;
            sub_state?: string;
            version?: string;
        };
    }

    const AGENT_STATES: AgentState[] = ['running', 'not-running', 'no-channel', 'not-installed'];

    let view = $state<HypervisorView | null>(null);

    const life = pageLife();
    onMount(() => {
        void load();
        return life.onReturn(() => void load());
    });

    async function load() {
        try {
            view = await api.get<HypervisorView>('/api/system/v1/hardware/hypervisor');
        } catch {
            view = null;
        }
    }

    function stateText(s: AgentState): string {
        switch (s) {
            case 'running':
                return t('running');
            case 'not-running':
                return t('not running');
            case 'no-channel':
                return t('no channel');
            default:
                return t('not installed');
        }
    }

    function stateClass(s: AgentState): string {
        return s === 'running' ? 'good' : s === 'not-running' ? 'bad' : 'warn';
    }

    /** the DMI's vendor and product where they add to the name */
    const machine = $derived(view ? [view.vendor, view.product].filter((s) => s && !(view?.name ?? '').includes(s)).join(' · ') : '');
</script>

{#if view?.available}
    <!-- task 58: a heading and a panel, as the other sections -->
    <h2 id="hypervisor">{t('Virtual machine')}<Help>{t('The system runs in a virtual machine. The hypervisor is what systemd detects; on KVM and QEMU the QEMU guest agent lets the host shut the system down cleanly, show its IP addresses and freeze the file systems for a consistent backup.')}</Help></h2>
    <section class="ol-card ol-hw-panel" data-panel="hypervisor">
        <dl class="ol-hw-versions">
            <dt>{t('Hypervisor')}</dt>
            <dd data-hypervisor="name">{view.name}{#if machine}{' '}<span class="ol-muted">({machine})</span>{/if}</dd>
            {#if view.agent}
                <dt>{t('QEMU guest agent')}</dt>
                <dd data-hypervisor="agent">
                    <span class="ol-badge ol-badge-sized {stateClass(view.agent.state)}" data-state={view.agent.state}><span class="ol-badge-now">{stateText(view.agent.state)}</span>{#each AGENT_STATES as st (st)}<span class="ol-badge-size" aria-hidden="true">{stateText(st)}</span>{/each}</span>
                    {#if view.agent.state === 'not-running' && view.agent.active_state}{' '}<span class="ol-muted hmm-mono" data-hypervisor="unit-state">{view.agent.active_state}{view.agent.sub_state ? ` (${view.agent.sub_state})` : ''}</span>{/if}
                </dd>
                {#if view.agent.version}
                    <dt>{t('Guest agent version')}</dt>
                    <dd data-hypervisor="version" class="hmm-mono">{view.agent.version}</dd>
                {/if}
            {/if}
        </dl>
        {#if view.agent?.state === 'no-channel'}
            <div class="ol-notice" data-hypervisor-hint>{t('The virtual machine has no guest agent channel. Switch on the option "QEMU Guest Agent" in the hypervisor (Proxmox VE: Options → QEMU Guest Agent), then stop the virtual machine completely and start it again - a reboot from inside the system is not enough. The host can then shut the system down cleanly, show its IP addresses and take consistent backups.')}</div>
        {:else if view.agent?.state === 'not-running'}
            <p class="ol-muted" data-hypervisor-hint>{t('The channel is there but the guest agent is not running. The Services page shows its log; a restart of the system starts it again.')}</p>
        {/if}
    </section>
{/if}

<style>
    .ol-hw-panel { display: flex; flex-direction: column; align-items: flex-start; gap: 8px; }
    .ol-hw-panel > p { margin: 0; }
    .ol-hw-versions { display: grid; grid-template-columns: max-content auto; gap: 4px 16px; margin: 0; align-items: baseline; }
    .ol-hw-versions dt { color: var(--hmm-fg-muted); }
    .ol-hw-versions dd { margin: 0; font-variant-numeric: tabular-nums; }
    .ol-hw-versions .ol-badge { margin-left: 0; }
    .ol-badge-sized { display: inline-grid; justify-items: center; }
    .ol-badge-sized > span { grid-area: 1 / 1; }
    .ol-badge-size { visibility: hidden; pointer-events: none; }
</style>
