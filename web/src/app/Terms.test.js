import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import config from "./config";
import terms, { TERMS_STATE } from "./Terms";

const updated = Date.UTC(2026, 11, 1) / 1000;
const deadline = Date.UTC(2027, 0, 1) / 1000;
const beforeDeadline = new Date(deadline * 1000 - 1);
const afterDeadline = new Date(deadline * 1000);

beforeEach(() => {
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
    expect(terms.state({ role: "user" })).toBe(TERMS_STATE.ACCEPTED);
    config.terms_last_updated = updated;
    config.terms_url = "";
    expect(terms.state({ role: "user" })).toBe(TERMS_STATE.ACCEPTED);
  });

  it("asks accounts that have not accepted the current terms", () => {
    expect(terms.state({ role: "user" })).toBe(TERMS_STATE.DUE);
    expect(terms.state({ role: "user", terms_accepted: updated - 1 })).toBe(TERMS_STATE.DUE);
    expect(terms.state({ role: "user", terms_accepted: updated })).toBe(TERMS_STATE.ACCEPTED);
  });

  it("goes from due to overdue at the deadline", () => {
    expect(terms.state({ role: "user" })).toBe(TERMS_STATE.DUE);
    vi.setSystemTime(afterDeadline);
    expect(terms.state({ role: "user" })).toBe(TERMS_STATE.OVERDUE);
  });

  it("is never overdue without a deadline", () => {
    config.terms_accept_deadline = 0;
    vi.setSystemTime(afterDeadline);
    expect(terms.state({ role: "user" })).toBe(TERMS_STATE.DUE);
  });

  it("is never overdue if a cached config.js predates the deadline setting", () => {
    delete config.terms_accept_deadline;
    vi.setSystemTime(afterDeadline);
    expect(terms.state({ role: "user" })).toBe(TERMS_STATE.DUE);
  });

  it("does not ask admins, anonymous users, or before the account was fetched", () => {
    vi.setSystemTime(afterDeadline);
    expect(terms.state({ role: "admin" })).toBe(TERMS_STATE.ACCEPTED);
    expect(terms.state(null)).toBe(TERMS_STATE.ACCEPTED);
    expect(terms.state(undefined)).toBe(TERMS_STATE.ACCEPTED);
  });
});

describe("Terms.deadline", () => {
  it("returns the deadline the server sets", () => {
    expect(terms.deadline()).toBe(deadline);
  });

  it("returns 0 if the server sets none", () => {
    config.terms_accept_deadline = 0;
    expect(terms.deadline()).toBe(0);
  });

  it("returns 0 if a cached config.js predates the setting, or it is not a time", () => {
    [undefined, null, NaN, Infinity, -1, "soon"].forEach((value) => {
      config.terms_accept_deadline = value;
      expect(terms.deadline()).toBe(0);
    });
    delete config.terms_accept_deadline;
    expect(terms.deadline()).toBe(0);
  });
});
