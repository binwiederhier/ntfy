// THIS FILE IS JUST AN EXAMPLE
//
// It is removed during the build process. The actual config is dynamically
// generated server-side and served by the ntfy server.
//
// During web development, you may change values here for rapid testing.

var config = {
  base_url: window.location.origin, // Change to test against a different server
  app_root: "/",
  enable_login: true,
  enable_oidc: false,
  require_login: false,
  enable_signup: true,
  enable_payments: false,
  enable_reservations: true,
  enable_emails: true,
  enable_calls: true,
  enable_web_push: true,
  billing_contact: "",
  terms_url: "",
  terms_last_updated: 0, // Unix timestamp
  terms_accept_deadline: 0, // Unix timestamp
  privacy_url: "",
  legal_notice_url: "",
  web_push_public_key: "",
  disallowed_topics: ["docs", "static", "file", "app", "account", "settings", "signup", "login", "v1"],
  config_hash: "dev", // Placeholder for development; actual value is generated server-side
};
