import { test, expect } from "./fixtures.js";

// require-login is switched on in the served config only, as payments are in navigation.spec.js
test.describe("with require-login", () => {
  test.beforeEach(async ({ page }) => {
    await page.route("**/config.js", async (route) => {
      const response = await route.fetch();
      // The test server has no SMTP, so password reset is switched on here too
      const body = (await response.text())
        .replace(/"require_login": false/, '"require_login": true')
        .replace(/"enable_reset_password": false/, '"enable_reset_password": true');
      await route.fulfill({ response, body });
    });
  });

  // The reset and verify links arrive by email; their tokens are only checked on submit or load
  const publicPages = [
    ["/signup", "Create a ntfy account"],
    ["/reset-password", "Reset password"],
    ["/account/password/reset/some-token", "Set a new password"],
    ["/account/email/verify/some-token", "Verification failed"],
  ];

  for (const [path, title] of publicPages) {
    test(`${path} is reachable logged out`, async ({ page }) => {
      await page.goto(path);
      await page.waitForLoadState("networkidle");
      await expect(page.getByText(title, { exact: true })).toBeVisible();
    });
  }

  test("/signup links back to the login page if signup is disabled", async ({ page }) => {
    await page.route("**/config.js", async (route) => {
      const response = await route.fetch();
      const body = (await response.text())
        .replace(/"require_login": false/, '"require_login": true')
        .replace(/"enable_signup": true/, '"enable_signup": false');
      await route.fulfill({ response, body });
    });
    await page.goto("/signup");
    await page.getByRole("link", { name: "Back to sign-in" }).click();
    await expect(page).toHaveURL("/login");
  });

  test("other pages redirect to the login page", async ({ page }) => {
    await page.goto("/settings");
    await expect(page).toHaveURL("/login");
  });
});
