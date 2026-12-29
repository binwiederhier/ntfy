import { test, expect, account, apiToken, subscribe } from "./fixtures.js";
import { baseURL, password, unique } from "./env.js";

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

test.describe("terms dialog, topic link after the deadline", () => {
  // The app logs users out on other 403s
  test("keeps the user logged in, and subscribes once they accept", async ({ page, request, users }) => {
    await setTerms(page, { deadline: now() - 60 });
    const username = await users.create();
    await loginToDialog(page, username);
    const topic = unique("topic");
    await page.route("**/v1/account/subscription", (route) =>
      route.fulfill({ status: 403, json: { code: 40303, http: 403, error: "forbidden" } }),
    );
    const rejected = page.waitForResponse((r) => new URL(r.url()).pathname === "/v1/account/subscription");
    await page.goto(`/${topic}`);
    expect((await rejected).status()).toBe(403);
    await expect(termsDialog(page)).toContainText("you cannot publish or receive messages");
    await expect(page).toHaveURL(new RegExp(`/${topic}$`));

    await page.unroute("**/v1/account/subscription");
    const added = page.waitForResponse((r) => new URL(r.url()).pathname === "/v1/account/subscription");
    await button(page, "I agree").click(); // Reloads the page
    expect((await added).status()).toBe(200);
    await expect(termsDialog(page)).toHaveCount(0);
    await expect(page.getByRole("button", { name: topic, exact: true })).toBeVisible();
    const token = await apiToken(request, username, password);
    expect((await account(request, token)).subscriptions.map((s) => s.topic)).toEqual([topic]);
  });
});

// Topics are used as the saved user, so that account has to accept the terms, not the browser
test.describe("terms dialog, saved credentials without a login", () => {
  const saveUser = async (page, username, pass) => {
    await page.goto("/settings");
    await page.getByRole("button", { name: "Add user" }).click();
    const dialog = page.getByRole("dialog", { name: "Add user" });
    await dialog.getByRole("textbox", { name: "Service URL, e.g. https://ntfy.sh", exact: true }).fill(baseURL);
    await dialog.getByRole("textbox", { name: "Username, e.g. phil", exact: true }).fill(username);
    await dialog.getByRole("textbox", { name: "Password", exact: true }).fill(pass);
    const fetched = page.waitForResponse((r) => new URL(r.url()).pathname === "/v1/account");
    await dialog.getByRole("button", { name: "Add", exact: true }).click();
    await fetched;
    await expect(dialog).toBeHidden();
  };

  // The browser's acceptance must not count for the account
  test.beforeEach(({ page }) => page.addInitScript((time) => localStorage.setItem("termsAccepted", time), String(now())));

  test("stores the acceptance with the account", async ({ page, request, users }) => {
    await setTerms(page, { deadline: now() + hour });
    const username = await users.create();
    await saveUser(page, username, password);
    await expect(termsDialog(page)).toContainText("You can do this until");
    await button(page, "I agree").click();
    await expect(termsDialog(page)).toBeHidden();
    const token = await apiToken(request, username, password);
    expect((await account(request, token)).terms_accepted).toBeGreaterThan(now() - 60);

    const fetched = page.waitForResponse((r) => new URL(r.url()).pathname === "/v1/account");
    await page.reload();
    await fetched;
    await expect(page.getByRole("button", { name: "Subscribe to topic" })).toBeVisible();
    await expect(termsDialog(page)).toHaveCount(0);
  });

  test("leaves the settings usable after the deadline, to remove the credentials", async ({ page, users }) => {
    await setTerms(page, { deadline: now() - 60 });
    await saveUser(page, await users.create(), password);
    await page.goto("/app");
    await expect(termsDialog(page)).toContainText("you cannot publish or receive messages");
    await expect(button(page, "Later")).toHaveCount(0);
    await button(page, "Go to settings").click();
    await expect(page).toHaveURL(/\/settings$/);
    await expect(termsDialog(page)).toBeHidden();
    await page.getByRole("table", { name: "Users table" }).getByRole("button", { name: "Delete user" }).click();
    await page.getByRole("button", { name: "All notifications" }).click();
    await expect(page).not.toHaveURL(/\/settings$/);
    await expect(termsDialog(page)).toHaveCount(0);
  });

  test("gives access back after the deadline", async ({ page, request, users }) => {
    await setTerms(page, { deadline: now() - 60 });
    const username = await users.create();
    await saveUser(page, username, password);
    await page.goto("/app");
    await button(page, "I agree").click(); // Reloads the page
    await expect(termsDialog(page)).toHaveCount(0);
    await subscribe(page, unique("topic"));
    const token = await apiToken(request, username, password);
    expect((await account(request, token)).terms_accepted).toBeGreaterThan(now() - 60);
  });

  test("treats credentials the server rejects as anonymous", async ({ page, users, admin }) => {
    await setTerms(page, { deadline: now() - 60 });
    const username = await users.create();
    await saveUser(page, username, "wrong-password");
    await page.goto("/app");
    await expect(page.getByRole("button", { name: "Subscribe to topic" })).toBeVisible();
    await expect(termsDialog(page)).toHaveCount(0);

    // Also if they become invalid while the dialog is open
    await page.goto("/settings");
    const deleteUser = page.getByRole("table", { name: "Users table" }).getByRole("button", { name: "Delete user" });
    await deleteUser.click();
    await expect(deleteUser).toHaveCount(0); // Or the next page load may cancel the delete
    await saveUser(page, username, password);
    await page.goto("/app");
    await expect(termsDialog(page)).toBeVisible();
    await admin.delete("/v1/users", { data: { username } });
    await button(page, "I agree").click();
    await expect(termsDialog(page)).toHaveCount(0);
  });
});
