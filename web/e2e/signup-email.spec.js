import { test, expect } from "./fixtures.js";
import { password, unique } from "./env.js";

// require-signup-email needs an SMTP server, which the e2e server does not have. So only the
// served config says that it is on, and the two API calls are answered here; the server side
// is covered by the Go tests (server_account_test.go).
test.describe("signup with a required email address", () => {
  test.beforeEach(async ({ page, serverConfig }) => {
    test.skip(!serverConfig.enable_signup, "signup disabled");
    await page.route("**/config.js", async (route) => {
      const response = await route.fetch();
      const body = (await response.text())
        .replace(/"require_signup_email": false/, '"require_signup_email": true')
        .replace(/"enable_emails": false/, '"enable_emails": true')
        .replace(/"terms_url": "[^"]*"/, '"terms_url": ""');
      await route.fulfill({ response, body });
    });
  });

  test("asks for the email address, and then to check the inbox", async ({ page }) => {
    const username = unique("user");
    const requests = [];
    await page.route("**/v1/account", async (route) => {
      if (route.request().method() !== "POST") {
        return route.fallback();
      }
      requests.push(route.request().postDataJSON());
      return route.fulfill({ json: { success: true } });
    });
    let loginAttempted = false;
    await page.route("**/v1/account/login", (route) => {
      loginAttempted = true;
      return route.fulfill({ status: 401, json: { code: 40101, http: 401, error: "unauthorized" } });
    });

    await page.goto("/signup");
    await page.getByRole("textbox", { name: "Username" }).fill(username);
    await page.getByRole("textbox", { name: "Password", exact: true }).fill(password);
    await page.getByRole("textbox", { name: "Confirm password" }).fill(password);
    const signupButton = page.getByRole("button", { name: "Sign up" });
    await expect(signupButton).toBeDisabled();

    // The address is required, and not called optional
    const email = page.getByRole("textbox", { name: "Email" });
    await expect(email).toHaveAttribute("required", "");
    await expect(page.getByText("optional")).toHaveCount(0);
    await email.fill("not-an-address");
    await expect(signupButton).toBeDisabled();
    await email.fill(`${username}@example.com`);
    await expect(signupButton).toBeEnabled();
    await signupButton.click();

    // No account yet: the page says so, and does not try to log in
    await expect(page.getByText("Check your inbox", { exact: true })).toBeVisible();
    await expect(page.getByText(`${username}@example.com`)).toBeVisible();
    await expect(page.getByRole("textbox", { name: "Username" })).toHaveCount(0);
    expect(requests).toEqual([{ username, password, email: `${username}@example.com`, accept_terms: false }]);
    expect(loginAttempted).toBe(false);
  });

  test("the link creates the account, and leads to the login", async ({ page }) => {
    await page.route("**/v1/account/email/verify", (route) => route.fulfill({ json: { success: true, account_created: true } }));
    await page.goto("/account/email/verify/sometoken");
    await expect(page.getByText("Account created", { exact: true })).toBeVisible();
    await page.getByRole("button", { name: "Sign in" }).click();
    await expect(page).toHaveURL(/\/login$/);
    await expect(page.getByRole("textbox", { name: "Username" })).toBeVisible();
  });

  test("an invalid link offers to sign up again", async ({ page }) => {
    const error = { code: 40051, http: 400, error: "invalid request: email verification link invalid or expired" };
    await page.route("**/v1/account/email/verify", (route) => route.fulfill({ status: 400, json: error }));
    await page.goto("/account/email/verify/sometoken");
    await expect(page.getByText("Verification failed", { exact: true })).toBeVisible();
    await page.getByRole("button", { name: "Sign up" }).click();
    await expect(page).toHaveURL(/\/signup$/);
  });
});
