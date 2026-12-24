import { test, expect, account, apiToken, subscribe } from "./fixtures.js";
import { password, unique } from "./env.js";

// When the terms changed and the deadline are only set in the page, or every other spec would see the
// dialog. So the server records acceptances here, but does not enforce the deadline; the Go tests
// cover that.
const hour = 3600;
const now = () => Math.floor(Date.now() / 1000);

// Intercepts the assignment in config.js instead of the request, which the service worker would answer
// after a reload
const setTerms = (page, { lastUpdated = now() - hour, deadline = 0 }) =>
  page.addInitScript(
    (terms) => {
      let config;
      Object.defineProperty(window, "config", {
        get: () => config,
        set: (value) => {
          config = { ...value, ...terms };
        },
      });
    },
    { terms_last_updated: lastUpdated, terms_accept_deadline: deadline },
  );

const termsDialog = (page) => page.getByRole("dialog", { name: "Terms of Service" });
const button = (page, name) => termsDialog(page).getByRole("button", { name, exact: true });

// Like login() in fixtures.js, which waits for the navigation; the open dialog hides that from the
// accessibility tree
const loginToDialog = async (page, username) => {
  await page.goto("/login");
  await page.getByRole("textbox", { name: "Username" }).fill(username);
  await page.getByRole("textbox", { name: "Password", exact: true }).fill(password);
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
  await expect(termsDialog(page)).toBeVisible();
};

test.beforeEach(({ serverConfig }) => {
  test.skip(!serverConfig.terms_url, "terms-url not set");
});

test.describe("terms dialog, anonymous", () => {
  test("is not shown unless the server sets when the terms changed", async ({ page }) => {
    await setTerms(page, { lastUpdated: 0 });
    await page.goto("/app");
    await expect(page.getByRole("button", { name: "Subscribe to topic" })).toBeVisible();
    await expect(termsDialog(page)).toHaveCount(0);
  });

  // The deadline has passed in this spec, but only applies to accounts
  test("can always be dismissed, and comes back until accepted", async ({ page, serverConfig }) => {
    await setTerms(page, { deadline: now() - 60 });
    await page.goto("/app");
    await expect(termsDialog(page).getByRole("link", { name: "Terms of Service" })).toHaveAttribute("href", serverConfig.terms_url);
    await expect(termsDialog(page)).not.toContainText("You can do this until");
    await button(page, "Later").click();
    await expect(termsDialog(page)).toBeHidden();
    await subscribe(page, unique("topic")); // Everything still works

    await page.reload();
    await button(page, "I agree").click();
    await expect(termsDialog(page)).toBeHidden();
    await page.reload();
    await expect(page.getByRole("button", { name: "Subscribe to topic" })).toBeVisible();
    await expect(termsDialog(page)).toHaveCount(0);
  });
});

test.describe("terms dialog, logged in", () => {
  test("stores the acceptance with the account", async ({ page, request, users }) => {
    await setTerms(page, { deadline: now() + hour });
    const username = await users.create();
    await loginToDialog(page, username);
    await expect(termsDialog(page)).toContainText("You can do this until");
    const token = await apiToken(request, username, password);
    expect((await account(request, token)).terms_accepted).toBeUndefined();

    await button(page, "I agree").click();
    await expect(termsDialog(page)).toBeHidden();
    expect((await account(request, token)).terms_accepted).toBeGreaterThan(now() - 60);
    const fetched = page.waitForResponse((r) => new URL(r.url()).pathname === "/v1/account");
    await page.reload();
    await fetched;
    await expect(page.getByRole("button", { name: "Subscribe to topic" })).toBeVisible();
    await expect(termsDialog(page)).toHaveCount(0);
  });

  test("blocks an open page when the deadline passes", async ({ page, users }) => {
    await setTerms(page, { deadline: now() + 10 });
    await loginToDialog(page, await users.create());
    await button(page, "Later").click();
    await expect(termsDialog(page)).toBeHidden();
    await expect(termsDialog(page)).toContainText("you cannot publish or receive messages", { timeout: 15_000 });
    await expect(button(page, "Later")).toHaveCount(0);
    await page.keyboard.press("Escape");
    await expect(termsDialog(page)).toBeVisible();
  });

  test("leaves the account page usable after the deadline", async ({ page, users }) => {
    await setTerms(page, { deadline: now() - 60 });
    await loginToDialog(page, await users.create());
    await button(page, "Go to account").click();
    await expect(page).toHaveURL(/\/account$/);
    await expect(termsDialog(page)).toBeHidden();
    await page.getByRole("button", { name: "Settings" }).click();
    await button(page, "I agree").click();
    await expect(termsDialog(page)).toHaveCount(0);
    await expect(page).toHaveURL(/\/settings$/);
  });
});
