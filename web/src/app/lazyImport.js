// Chunk names change with every build, so a tab opened before a server upgrade can ask for files
// that are gone (with the service worker, its update removes them from the cache too). The import
// then fails and the error boundary shows "ntfy crashed". Reload once to pick up the new build.
//
// The timestamp in sessionStorage stops a reload loop if the file is missing for another reason.
// When offline, or when sessionStorage can't be used, the error goes to the error boundary as before.

const RELOAD_KEY = "ntfy-lazy-import-reload";
export const RELOAD_GUARD_MS = 30 * 1000;

const markReload = () => {
  try {
    const last = Number(window.sessionStorage.getItem(RELOAD_KEY)) || 0;
    if (Date.now() - last < RELOAD_GUARD_MS) return false;
    window.sessionStorage.setItem(RELOAD_KEY, String(Date.now()));
    return true;
  } catch {
    return false;
  }
};

export const importWithReload = async (factory) => {
  try {
    return await factory();
  } catch (e) {
    if (navigator?.onLine === false || !markReload()) throw e;
    console.log("[lazyImport] Failed to load part of the app, reloading the page", e);
    window.location.reload();
    return new Promise(() => {}); // keep Suspense waiting until the page reloads
  }
};
