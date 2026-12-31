import { test, expect, account, apiToken, login, subscribe } from "./fixtures.js";
import { baseURL, password, unique } from "./env.js";

// When the terms changed and the deadline are only set in the page, or every other spec would see the
// dialog. So the server records acceptances here, but does not enforce the deadline; the Go tests
// cover that.
const hour = 3600;
const day = 24 * hour;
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

// Poses as a config.js that the browser or a CDN cached before the server was upgraded: settings that
// came with later versions are missing from it
const setStaleConfig = (page, { missing, lastUpdated }) =>
  page.addInitScript(
    (stale) => {
      let config;
      Object.defineProperty(window, "config", {
        get: () => config,
        set: (value) => {
          config = { ...value, ...stale.terms };
          stale.missing.forEach((key) => delete config[key]);
        },
      });
    },
    { missing, terms: lastUpdated ? { terms_last_updated: lastUpdated } : {} },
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

test("anonymous users are not asked to accept the terms", async ({ page }) => {
  await setTerms(page, { deadline: now() - 60 });
  await page.goto("/app");
  await subscribe(page, unique("topic"));
  await expect(termsDialog(page)).toHaveCount(0);
});

test.describe("config.js cached from before an upgrade", () => {
  const crashed = (page) => page.getByText("Oh no, ntfy crashed");

  test("does not crash the app if it has none of the terms settings", async ({ page, users }) => {
    await setStaleConfig(page, { missing: ["terms_url", "terms_last_updated", "terms_accept_deadline"] });
    await login(page, await users.create());
    await expect(page.getByRole("button", { name: "Subscribe to topic" })).toBeVisible();
    await expect(crashed(page)).toHaveCount(0);
    await expect(termsDialog(page)).toHaveCount(0);
  });

  test("asks without a deadline if it has no deadline setting", async ({ page, users }) => {
    await setStaleConfig(page, { missing: ["terms_accept_deadline"], lastUpdated: now() - hour });
    await loginToDialog(page, await users.create());
    await expect(crashed(page)).toHaveCount(0);
    await expect(termsDialog(page)).toContainText("you will be asked again");
    await expect(termsDialog(page)).not.toContainText("left to accept");
  });
});

test.describe("terms dialog, logged in", () => {
  test("is not shown unless the server sets when the terms changed", async ({ page, users }) => {
    await setTerms(page, { lastUpdated: 0 });
    await login(page, await users.create());
    await expect(termsDialog(page)).toHaveCount(0);
  });

  test("can be put off without a deadline, and comes back until accepted", async ({ page, users, serverConfig }) => {
    await setTerms(page, {});
    await loginToDialog(page, await users.create());
    await expect(termsDialog(page).getByRole("link", { name: "Terms of Service" })).toHaveAttribute("href", serverConfig.terms_url);
    await expect(termsDialog(page)).toContainText("you will be asked again");
    await expect(termsDialog(page).locator("strong")).toHaveCount(0); // No consequences
    await expect(termsDialog(page)).not.toContainText("left to accept");
    await button(page, "Later").click();
    await expect(termsDialog(page)).toBeHidden();
    await page.reload();
    await expect(termsDialog(page)).toBeVisible();
  });

  test("stores the acceptance with the account", async ({ page, request, users }) => {
    await setTerms(page, { deadline: now() + hour });
    const username = await users.create();
    await loginToDialog(page, username);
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

  test("closes once accepted if the browser's clock is behind", async ({ page, users }) => {
    await page.clock.setFixedTime((now() - day) * 1000);
    await setTerms(page, {});
    await loginToDialog(page, await users.create());
    await page.route("**/v1/account", (route) => route.abort()); // Or the refetch hides the bug
    await button(page, "I agree").click();
    await expect(termsDialog(page)).toBeHidden();
  });

  const deadlines = [
    { deadline: 5 * day + hour, left: "5 days left to accept" },
    { deadline: day + hour, left: "1 day left to accept" },
    { deadline: 3 * hour, left: "Less than a day left to accept" },
  ];
  deadlines.forEach(({ deadline, left }) => {
    test(`shows the consequence in bold, and the time left: ${left}`, async ({ page, users }) => {
      await setTerms(page, { deadline: now() + deadline });
      await loginToDialog(page, await users.create());
      // With the time, since the deadline is rarely at the end of a day for the user
      await expect(termsDialog(page).locator("strong")).toContainText(/before .+\d:\d\d.*, this account can no longer publish messages/);
      await expect(termsDialog(page).getByText(left, { exact: true })).toBeVisible();
    });
  });

  test("blocks an open page when the deadline passes", async ({ page, users }) => {
    await setTerms(page, { deadline: now() + 10 });
    await loginToDialog(page, await users.create());
    await button(page, "Later").click();
    await expect(termsDialog(page)).toBeHidden();
    await expect(termsDialog(page)).toContainText("this account cannot publish messages", { timeout: 15_000 });
    await expect(termsDialog(page)).not.toContainText("left to accept");
    await expect(button(page, "Later")).toHaveCount(0);
    await page.keyboard.press("Escape");
    await expect(termsDialog(page)).toBeVisible();
  });

  test("only offers to delete the account if the user can", async ({ page, users }) => {
    await setTerms(page, { deadline: now() - 60 });
    await loginToDialog(page, await users.create());
    await expect(termsDialog(page).locator("strong")).toContainText("this account cannot publish messages");
    await expect(termsDialog(page)).toContainText("you can delete your account");

    // Users from the server config cannot delete their account
    await page.route("**/v1/account", async (route) => {
      const response = await route.fetch();
      await route.fulfill({ response, json: { ...(await response.json()), provisioned: true } });
    });
    await page.reload();
    await expect(termsDialog(page).locator("strong")).toContainText("this account cannot publish messages");
    await expect(termsDialog(page)).not.toContainText("delete your account");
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
    await expect(termsDialog(page)).toContainText("this account cannot publish messages");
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

// Topics are used as the saved user, so that account has to accept the terms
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

  test("stores the acceptance with the account", async ({ page, request, users }) => {
    await setTerms(page, { deadline: now() + hour });
    const username = await users.create();
    await saveUser(page, username, password);
    await expect(termsDialog(page).locator("strong")).toContainText("this account can no longer publish messages");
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
    await expect(termsDialog(page).locator("strong")).toContainText("the user saved in this browser cannot publish messages");
    await expect(termsDialog(page)).toContainText("you can remove this user in the settings");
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
