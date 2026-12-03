import { test, expect } from '@playwright/test';

// escapeHtml was a textContent -> innerHTML round trip, which escapes &, < and >
// but not quotes: a text node does not need them escaped. Its output is also
// dropped into attribute values in ~36 places (title=", value=", data-*="),
// where a double quote closes the attribute early. The values reaching those
// attributes include chain addresses, worker ids and customer-supplied fuzz
// campaign titles, and this console holds admin-authenticated API access.
//
// This drives the real rendering path rather than calling the escaper directly,
// which is not reachable from page scope anyway: the transaction table renders
// `from` and `to` into title="...".
test.describe('Dashboard HTML escaping', () => {
  test('a quote in transaction data cannot break out of an attribute', async ({ page }) => {
    const payload = '" onmouseover="window.__xss=1';

    await page.route('**/api/tx/pool*', async (route) => {
      await route.fulfill({
        status: 200,
        contentType: 'application/json',
        body: JSON.stringify({
          txs: [
            {
              tx_hash: 'tx-escaping-probe',
              from: payload,
              to: 'HMC-recipient',
              amount_units: 100000000,
              fee_units: 1000,
              nonce: 1,
              status: 'pending',
            },
          ],
        }),
      });
    });

    await page.goto('/#wallet');
    await page.waitForSelector('body.js-ui', { timeout: 15_000 });
    await page.waitForFunction(
      () => (document.getElementById('tx-pool-rows')?.children.length ?? 0) > 0,
      undefined,
      { timeout: 20_000 },
    );

    const res = await page.evaluate(() => {
      const tb = document.getElementById('tx-pool-rows');
      const cells = Array.from(tb?.querySelectorAll('td') ?? []) as HTMLElement[];
      return {
        // Any attribute the payload managed to create is a breakout.
        handlerAttrs: cells.filter((c) => c.hasAttribute('onmouseover')).length,
        xssRan: Boolean((window as any).__xss),
        // The value must still round-trip intact: escaping, not mangling.
        titles: cells.map((c) => c.getAttribute('title')).filter(Boolean),
      };
    });

    expect(res.handlerAttrs, 'the payload closed the title attribute and added a handler').toBe(0);
    expect(res.xssRan, 'injected script executed in the dashboard').toBe(false);
    expect(res.titles).toContain('" onmouseover="window.__xss=1');
  });
});
