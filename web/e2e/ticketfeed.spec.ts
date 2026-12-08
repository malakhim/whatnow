import { createServer } from 'node:http';
import type { AddressInfo } from 'node:net';
import type { APIRequestContext } from '@playwright/test';
import { setClock } from './clock';
import { expect, setUp, startDay, test } from './fixtures';

/** Two tickets, in the body that `whatnow jira push` sends. */
const feed = (notes: string) =>
	JSON.stringify({
		tickets: [
			{ key: 'ACME-7', title: 'Fix the login', notes, url: 'https://tracker.example.com/ACME-7' },
			{ key: 'ACME-8', title: 'Tidy the docs', url: 'https://tracker.example.com/ACME-8' }
		]
	});

/** The notes of the task that holds a ticket's key. */
async function notesOf(request: APIRequestContext, key: string): Promise<string | undefined> {
	const tasks: { notes: string; refs: { label: string }[] | null }[] = await (await request.get('/api/v1/tasks')).json();
	return tasks.find((t) => t.refs?.some((r) => r.label === key))?.notes;
}

test("A ticket feed's tickets are picked in the morning, neither a pick nor a skip comes back, and the next morning's start refreshes a pick", async ({ page, request }) => {
	const auth: (string | undefined)[] = [];
	let notes = 'Seen on staging';
	const server = createServer((req, res) => {
		auth.push(req.headers.authorization);
		res.setHeader('Content-Type', 'application/json');
		res.end(feed(notes));
	});
	await new Promise<void>((resolve) => server.listen(0, '127.0.0.1', resolve));
	const url = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;
	try {
		await setUp(request);

		await page.goto('/settings/integrations');
		const card = page.locator('.card', { hasText: 'Ticket feed' });
		await card.getByRole('button', { name: /Ticket feed/ }).click();
		const address = card.getByLabel('Address');
		const token = card.getByLabel('Token');
		await address.fill(url);
		await token.fill('e2e-token');
		await card.getByRole('button', { name: 'Save' }).click();
		await expect(page.getByText('Saved Ticket feed — switch it on to pull')).toBeVisible();
		await card.getByRole('switch').check();
		// The address is a secret as well as the token, since a feed can carry its token in the path.
		for (const field of [address, token]) {
			await expect(field).toHaveValue('');
			await expect(field).toHaveAttribute('placeholder', 'Leave blank to keep');
		}
		await expect(card.getByRole('button', { name: 'Pull', exact: true })).toBeEnabled();

		await page.goto('/morning');
		const chip = page.getByRole('button', { name: '↻ Ticket feed' });
		await chip.click();
		await expect(page.getByText('Ticket feed · 2')).toBeVisible();
		await page.getByRole('button', { name: 'Skip ACME-8' }).click();
		await page.getByRole('checkbox', { name: 'Pick ACME-7' }).check();
		await page.getByRole('button', { name: 'Add 1' }).click();
		await expect(page.getByText('Added 1.')).toBeVisible();

		await chip.click();
		await expect(page.getByText('Nothing new in Ticket feed.')).toBeVisible();
		expect(auth).toEqual(['Bearer e2e-token', 'Bearer e2e-token']);
		expect(await notesOf(request, 'ACME-7')).toBe('Seen on staging');

		// Day one's start refreshes nothing, since the feed's notes match the pick.
		await startDay(request, '');
		expect(auth).toHaveLength(3);
		expect(await notesOf(request, 'ACME-7')).toBe('Seen on staging');

		// The next morning's start refreshes the picked ticket's task from the feed's new notes.
		notes = 'Seen on staging and on production';
		setClock(new Date(Date.now() + 86_400_000));
		await page.goto('/morning');
		await expect(page.getByText("Here's what's still open")).toBeVisible();
		await page.getByRole('button', { name: 'Next →' }).click();
		await page.getByRole('button', { name: 'Next →' }).click();
		await page.getByRole('button', { name: 'Plan my day →' }).click();
		const toast = page.getByRole('status').filter({ hasText: 'Ticket feed updated 1 task' });
		await expect(toast).toBeVisible();
		expect(auth).toHaveLength(4);
		await expect.poll(() => notesOf(request, 'ACME-7')).toBe('Seen on staging and on production');

		await toast.getByRole('button', { name: 'Undo' }).click();
		await expect(toast).toHaveCount(0);
		await expect.poll(() => notesOf(request, 'ACME-7')).toBe('Seen on staging');
	} finally {
		server.close();
	}
});
