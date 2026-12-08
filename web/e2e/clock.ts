import { mkdtempSync, renameSync, rmSync, utimesSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

/**
 * The file the e2e server reads its time from, through WHATNOW_DEMO_CLOCK. Each run has its own,
 * so a second invocation, even one that only lists tests, never moves another run's day. The
 * process that loads the config first makes it. The workers it starts inherit its path.
 */
export const clockFile = (() => {
	const inherited = process.env.WHATNOW_E2E_CLOCK;
	if (inherited) return inherited;
	const dir = mkdtempSync(join(tmpdir(), 'whatnow-e2e-'));
	process.once('exit', () => rmSync(dir, { recursive: true, force: true }));
	const file = join(dir, 'clock');
	process.env.WHATNOW_E2E_CLOCK = file;
	return file;
})();

/** Sets the server's clock to `at`. It runs on in real time from there. */
export function setClock(at: Date): void {
	const pad = (n: number) => String(n).padStart(2, '0');
	const minute = new Date(at);
	minute.setSeconds(0, 0);
	const text = `${minute.getFullYear()}-${pad(minute.getMonth() + 1)}-${pad(minute.getDate())} ${pad(minute.getHours())}:${pad(minute.getMinutes())}`;
	// The server adds the time since the file's mtime to the text, which drops the seconds. Dating
	// the file back by those seconds keeps the clock exact. The rename keeps the server from reading
	// a half-written file.
	const mtime = new Date(Date.now() - (at.getTime() - minute.getTime()));
	const tmp = `${clockFile}.tmp`;
	writeFileSync(tmp, text);
	utimesSync(tmp, mtime, mtime);
	renameSync(tmp, clockFile);
}
