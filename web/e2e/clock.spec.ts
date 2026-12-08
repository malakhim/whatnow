import type { APIRequestContext } from '@playwright/test';
import { setClock } from './clock';
import { expect, test } from './fixtures';

const day = (at: Date) => at.toLocaleDateString('en-CA');
const serverDay = async (request: APIRequestContext) => (await (await request.get('/api/v1/today')).json()).date;

test("the server's day follows setClock", async ({ request }) => {
	expect(await serverDay(request)).toBe(day(new Date()));

	const tomorrow = new Date(Date.now() + 86_400_000);
	setClock(tomorrow);
	expect(await serverDay(request)).toBe(day(tomorrow));
});
