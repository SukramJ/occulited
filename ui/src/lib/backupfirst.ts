// occulited task 225: the Updates page backs up before it installs, as `occulited update install`
// does (cmd/occulited/update.go, --no-backup to skip it): Back up now to every enabled target
// (POST /backup/run), waited for; the install goes on when at least one target holds the new
// backup. The page asks for it in the install question, on by default while a target is enabled.

/** What this needs of GET /backup/targets' targets. */
export interface BackupTarget {
    id: string;
    name: string;
    enabled: boolean;
    state: {state: string};
    last_backup?: {at: string; ok: boolean; name?: string; error?: string};
}

export interface BackupApi {
    targets(): Promise<BackupTarget[]>;
    run(): Promise<void>;
}

/** The enabled targets, by name. */
export const enabledTargets = (list: BackupTarget[]): BackupTarget[] => list.filter((x) => x.enabled);

/**
 * The outcome of a backup before the install: `ok` when at least one target holds the new backup.
 * `reason` says why not: `none` (no target enabled), `running` (a backup runs already), `failed`
 * (every target failed), `timeout`; `targets` are the names that hold it, or that failed.
 */
export interface BackupOutcome {
    ok: boolean;
    reason?: 'none' | 'running' | 'failed' | 'timeout';
    targets: string[];
}

/**
 * runBackup starts the backup to every enabled target and waits for each to end. A target has
 * ended when it no longer runs and its last backup is another one than before the start - told by
 * the target's own record, not by the browser's clock, which need not be the system's.
 */
export async function runBackup(api: BackupApi, onStart: (names: string[]) => void, opts: {pollMs?: number; waitMs?: number; sleep?: (ms: number) => Promise<void>; now?: () => number} = {}): Promise<BackupOutcome> {
    const pollMs = opts.pollMs ?? 3000;
    const waitMs = opts.waitMs ?? 30 * 60_000;
    const sleep = opts.sleep ?? ((ms: number) => new Promise<void>((r) => setTimeout(r, ms)));
    const now = opts.now ?? Date.now;
    const before = enabledTargets(await api.targets());
    if (before.length === 0) return {ok: false, reason: 'none', targets: []};
    const busy = before.filter((x) => x.state.state === 'running');
    if (busy.length > 0) return {ok: false, reason: 'running', targets: busy.map((x) => x.name)};
    const last = new Map(before.map((x) => [x.id, x.last_backup?.at ?? '']));
    await api.run();
    onStart(before.map((x) => x.name));
    const deadline = now() + waitMs;
    for (;;) {
        await sleep(pollMs);
        const list = enabledTargets(await api.targets()).filter((x) => last.has(x.id));
        const ended = list.every((x) => x.state.state !== 'running' && !!x.last_backup && x.last_backup.at !== last.get(x.id));
        if (ended) {
            const ok = list.filter((x) => x.last_backup?.ok);
            return ok.length > 0 ? {ok: true, targets: ok.map((x) => x.name)} : {ok: false, reason: 'failed', targets: list.map((x) => x.name)};
        }
        if (now() > deadline) return {ok: false, reason: 'timeout', targets: []};
    }
}
