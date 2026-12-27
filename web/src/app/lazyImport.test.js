import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { importWithReload, RELOAD_GUARD_MS } from "./lazyImport";

const failingImport = () => Promise.reject(new TypeError("Failed to fetch dynamically imported module"));

// "pending" if the promise hasn't settled once pending callbacks ran.
const settledState = (promise) =>
  Promise.race([
    promise.then(
      () => "resolved",
      () => "rejected",
    ),
    new Promise((resolve) => {
      setTimeout(() => resolve("pending"), 0);
    }),
  ]);

let store;
let reload;

beforeEach(() => {
  store = new Map();
  reload = vi.fn();
  vi.stubGlobal("window", {
    ...globalThis.window,
    location: { ...globalThis.window.location, reload },
    sessionStorage: {
      getItem: (key) => (store.has(key) ? store.get(key) : null),
      setItem: (key, value) => store.set(key, String(value)),
    },
  });
  vi.stubGlobal("navigator", { onLine: true });
  vi.spyOn(Date, "now").mockReturnValue(100_000);
  vi.spyOn(console, "log").mockImplementation(() => {});
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("importWithReload", () => {
  it("returns the module when the import works", async () => {
    const module = { default: "component" };
    await expect(importWithReload(() => Promise.resolve(module))).resolves.toBe(module);
    expect(reload).not.toHaveBeenCalled();
  });

  it("reloads once and keeps waiting when the import fails", async () => {
    expect(await settledState(importWithReload(failingImport))).toBe("pending");
    expect(reload).toHaveBeenCalledTimes(1);
    expect(store.get("ntfy-lazy-import-reload")).toBe("100000");
  });

  it("passes the error on when it fails again right after a reload", async () => {
    store.set("ntfy-lazy-import-reload", String(100_000 - RELOAD_GUARD_MS + 1));
    await expect(importWithReload(failingImport)).rejects.toThrow("dynamically imported module");
    expect(reload).not.toHaveBeenCalled();
  });

  it("passes the error on when offline", async () => {
    vi.stubGlobal("navigator", { onLine: false });
    await expect(importWithReload(failingImport)).rejects.toThrow("dynamically imported module");
    expect(reload).not.toHaveBeenCalled();
  });

  it("passes the error on when sessionStorage is blocked", async () => {
    window.sessionStorage.setItem = () => {
      throw new Error("SecurityError");
    };
    await expect(importWithReload(failingImport)).rejects.toThrow("dynamically imported module");
    expect(reload).not.toHaveBeenCalled();
  });
});
