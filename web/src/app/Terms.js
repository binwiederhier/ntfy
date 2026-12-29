import config from "./config";
import { Role } from "./AccountApi";
import session from "./Session";

const LOCALSTORAGE_KEY = "termsAccepted";

export const TERMS_STATE = {
  ACCEPTED: "accepted", // Nothing to do: accepted, exempt, or the server does not ask
  DUE: "due", // Not accepted yet; the user may put it off
  OVERDUE: "overdue", // Accounts only: the deadline has passed, and the server denies access to topics
};

/**
 * Tells whether the user still has to accept the server's current terms of service.
 *
 * The acceptance of users with an account is stored with that account, and the server enforces the
 * deadline (see Manager.Authorize in user/manager.go). That includes users who did not log in, but
 * saved the credentials of an account, e.g. in the subscribe dialog (see useTermsState). Anonymous
 * users are asked, but never blocked; localStorage only remembers that they accepted, so they are not
 * asked again.
 */
class Terms {
  /**
   * Returns whether the server asks users to accept its terms.
   */
  enabled() {
    return !!config.terms_url && !!config.terms_last_updated;
  }

  /**
   * Returns the TERMS_STATE of the user. If they have an account, it is not set until it was fetched;
   * they are not asked until then.
   */
  state(account, hasAccount = session.exists()) {
    if (!this.enabled()) {
      return TERMS_STATE.ACCEPTED;
    }
    if (!hasAccount) {
      return this.anonymousAcceptedAt() >= config.terms_last_updated ? TERMS_STATE.ACCEPTED : TERMS_STATE.DUE;
    }
    if (!account || account.role === Role.ADMIN || (account.terms_accepted || 0) >= config.terms_last_updated) {
      return TERMS_STATE.ACCEPTED;
    }
    return config.terms_accept_deadline && Date.now() >= config.terms_accept_deadline * 1000 ? TERMS_STATE.OVERDUE : TERMS_STATE.DUE;
  }

  anonymousAcceptedAt() {
    return Number(localStorage.getItem(LOCALSTORAGE_KEY)) || 0;
  }

  acceptAnonymously() {
    localStorage.setItem(LOCALSTORAGE_KEY, Math.floor(Date.now() / 1000).toString());
  }
}

const terms = new Terms();
export default terms;
