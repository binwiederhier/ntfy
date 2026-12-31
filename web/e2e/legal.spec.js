import { test, expect } from "./fixtures.js";

// The terms, privacy and legal notice links come from the server config; a remote server may
// not set them all, so each spec checks only the links the served config has
const legalLinks = (config) =>
  [
    { name: "Terms of Service", url: config.terms_url },
    { name: "Privacy Policy", url: config.privacy_url },
    { name: "Legal Notice", url: config.legal_notice_url },
  ].filter((link) => link.url);

test.describe("legal links", () => {
  test("are shown at the bottom of the navigation", async ({ page, serverConfig }) => {
    const links = legalLinks(serverConfig);
    test.skip(links.length === 0, "server sets no legal URLs");
    await page.goto("/app");
    const nav = page.getByRole("navigation", { name: "Legal" });
    for (const link of links) {
      await expect(nav.getByRole("link", { name: link.name })).toHaveAttribute("href", link.url);
    }
  });

  test("are shown on the login and signup pages", async ({ page, serverConfig }) => {
    const links = legalLinks(serverConfig);
    test.skip(links.length === 0, "server sets no legal URLs");
    for (const path of ["/login", "/signup"]) {
      await page.goto(path);
      const nav = page.getByRole("navigation", { name: "Legal" });
      for (const link of links) {
        await expect(nav.getByRole("link", { name: link.name })).toHaveAttribute("href", link.url);
      }
    }
  });
});

test.describe("legal links with the upgrade banner", () => {
  // Payments are switched on in the served config only, as in navigation.spec.js
  test.beforeEach(async ({ page }) => {
    await page.route("**/config.js?*", async (route) => {
      const response = await route.fetch();
      const body = (await response.text()).replace(/"enable_payments": false/, '"enable_payments": true');
      await route.fulfill({ response, body });
    });
    const limits = { messages: 250, messages_expiry_duration: 43200, emails: 5, calls: 0, reservations: 0 };
    await page.route("**/v1/account/billing/tiers", (route) => route.fulfill({ json: [{ limits }] }));
  });

  test("are shown above the banner", async ({ page, serverConfig }) => {
    test.skip(legalLinks(serverConfig).length === 0, "server sets no legal URLs");
    await page.goto("/app");
    const banner = page.getByRole("button", { name: /Upgrade to ntfy Pro/ });
    const nav = page.getByRole("navigation", { name: "Legal" });
    await expect(banner).toBeVisible();
    await expect(nav).toBeVisible();
    const navBox = await nav.boundingBox();
    const bannerBox = await banner.boundingBox();
    expect(navBox.y + navBox.height).toBeLessThanOrEqual(bannerBox.y);
  });
});
