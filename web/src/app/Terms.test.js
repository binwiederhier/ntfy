import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import config from "./config";
import terms, { TERMS_STATE } from "./Terms";

const updated = Date.UTC(2026, 11, 1) / 1000;
const deadline = Date.UTC(2027, 0, 1) / 1000;
const beforeDeadline = new Date(deadline * 1000 - 1);
const afterDeadline = new Date(deadline * 1000);

const logIn = () => {
  localStorage.setItem("user", "phil");
  localStorage.setItem("token", "tk_123");
};

beforeEach(() => {
  localStorage.clear();
  vi.useFakeTimers();
  vi.setSystemTime(beforeDeadline);
  Object.assign(config, { terms_url: "https://ntfy.sh/docs/terms/", terms_last_updated: updated, terms_accept_deadline: deadline });
});

afterEach(() => {
  vi.useRealTimers();
  delete config.terms_url;
  delete config.terms_last_updated;
  delete config.terms_accept_deadline;
});

describe("Terms.state", () => {
  it("asks nobody unless the server sets the terms and when they changed", () => {
    config.terms_last_updated = 0;
    expect(terms.state(null)).toBe(TERMS_STATE.ACCEPTED);
    config.terms_last_updated = updated;
    config.terms_url = "";
    expect(terms.state(null)).toBe(TERMS_STATE.ACCEPTED);
  });

  it("goes from due to overdue at the deadline for accounts", () => {
    logIn();
    expect(terms.state({ role: "user" })).toBe(TERMS_STATE.DUE);
    vi.setSystemTime(afterDeadline);
    expect(terms.state({ role: "user" })).toBe(TERMS_STATE.OVERDUE);
  });

  it("is never overdue for anonymous users", () => {
    vi.setSystemTime(afterDeadline);
    expect(terms.state(null)).toBe(TERMS_STATE.DUE);
  });

  it("is never overdue without a deadline", () => {
    logIn();
    config.terms_accept_deadline = 0;
    vi.setSystemTime(afterDeadline);
    expect(terms.state({ role: "user" })).toBe(TERMS_STATE.DUE);
  });

  it("remembers what anonymous users accepted, until the terms change again", () => {
    terms.acceptAnonymously();
    expect(terms.state(null)).toBe(TERMS_STATE.ACCEPTED);
    config.terms_last_updated = deadline;
    expect(terms.state(null)).toBe(TERMS_STATE.DUE);
  });

  it("remembers what anonymous users accepted if the browser's clock is behind", () => {
    vi.setSystemTime(new Date((updated - 1) * 1000));
    terms.acceptAnonymously();
    expect(terms.state(null)).toBe(TERMS_STATE.ACCEPTED);
  });

  it("asks anonymous users again if the terms changed before they accepted on a page loaded earlier", () => {
    terms.acceptAnonymously();
    config.terms_last_updated = updated + 3600;
    expect(terms.state(null)).toBe(TERMS_STATE.DUE);
  });

  it("uses the account's acceptance for logged-in users, not the browser's", () => {
    terms.acceptAnonymously();
    logIn();
    expect(terms.state({ role: "user" })).toBe(TERMS_STATE.DUE);
    expect(terms.state({ role: "user", terms_accepted: updated - 1 })).toBe(TERMS_STATE.DUE);
    expect(terms.state({ role: "user", terms_accepted: updated })).toBe(TERMS_STATE.ACCEPTED);
  });

  it("uses the account of saved credentials without a login, not the browser's acceptance", () => {
    terms.acceptAnonymously();
    expect(terms.state({ role: "user" }, true)).toBe(TERMS_STATE.DUE);
    expect(terms.state({ role: "user", terms_accepted: updated }, true)).toBe(TERMS_STATE.ACCEPTED);
    vi.setSystemTime(afterDeadline);
    expect(terms.state({ role: "user" }, true)).toBe(TERMS_STATE.OVERDUE);
    expect(terms.state({ role: "admin" }, true)).toBe(TERMS_STATE.ACCEPTED);
    expect(terms.state(undefined, true)).toBe(TERMS_STATE.ACCEPTED); // Not fetched yet
  });

  it("does not ask admins, or before the account was fetched", () => {
    logIn();
    vi.setSystemTime(afterDeadline);
    expect(terms.state({ role: "admin" })).toBe(TERMS_STATE.ACCEPTED);
    expect(terms.state(null)).toBe(TERMS_STATE.ACCEPTED);
  });
});
