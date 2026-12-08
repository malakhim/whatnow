import { setClock } from './clock';
import { expect, test } from './fixtures';

const day = (at: Date) => at.toLocaleDateString('en-CA');

test('a test can leave the server a day ahead', async ({ request }) => {
	setClock(new Date(Date.now() + 86_400_000));
	expect((await (await request.get('/api/v1/today')).json()).date).not.toBe(day(new Date()));
});

// Runs after the test above, which leaves the clock a day ahead.
test('the next test starts with the server back at the real time', async ({ request }) => {
	expect((await (await request.get('/api/v1/today')).json()).date).toBe(day(new Date()));
});
