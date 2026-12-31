import config from "./config";
import { Role } from "./AccountApi";

export const TERMS_STATE = {
  ACCEPTED: "accepted", // Nothing to do: accepted, exempt, or the server does not ask
  DUE: "due", // Not accepted yet; the user may put it off
  OVERDUE: "overdue", // The deadline has passed, and the server denies access to topics
};

/**
 * Tells whether the user still has to accept the server's current terms of service. This is stored with
 * their account, and the server enforces the deadline. Anonymous users are not asked.
 */
class Terms {
  /**
   * Returns whether the server asks users to accept its terms.
   */
  enabled() {
    return !!config.terms_url && !!config.terms_last_updated;
  }

  /**
   * Returns the time (Unix timestamp) by which users have to accept the terms, or 0 if the server sets
   * none. A config.js that the browser or a CDN cached before the server was upgraded does not have
   * the setting at all.
   */
  deadline() {
    const deadline = config.terms_accept_deadline;
    return Number.isFinite(deadline) && deadline > 0 ? deadline : 0;
  }

  /**
   * Returns the TERMS_STATE of the account. It is not set for anonymous users, and until it was fetched.
   */
  state(account) {
    if (!this.enabled() || !account || account.role === Role.ADMIN || (account.terms_accepted || 0) >= config.terms_last_updated) {
      return TERMS_STATE.ACCEPTED;
    }
    const deadline = this.deadline();
    return deadline && Date.now() >= deadline * 1000 ? TERMS_STATE.OVERDUE : TERMS_STATE.DUE;
  }
}

const terms = new Terms();
export default terms;
