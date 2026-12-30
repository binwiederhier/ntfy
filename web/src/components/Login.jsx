import * as React from "react";
import { useEffect, useState } from "react";
import { Typography, TextField, Button, Box, IconButton, InputAdornment } from "@mui/material";
import WarningAmberIcon from "@mui/icons-material/WarningAmber";
import { NavLink } from "react-router-dom";
import { useTranslation } from "react-i18next";
import Visibility from "@mui/icons-material/Visibility";
import VisibilityOff from "@mui/icons-material/VisibilityOff";
import accountApi from "../app/AccountApi";
import AvatarBox from "./AvatarBox";
import LegalLinks from "./LegalLinks";
import session from "../app/Session";
import routes from "./routes";
import { UnauthorizedError } from "../app/errors";
import { accountOIDCStartUrl, accountOIDCFinishUrl } from "../app/utils";
import { fadeReload } from "../app/transition";

// All tabs share the same ntfy session. Hold the lock through token issuance and
// storage so a second login cannot overwrite a session that logout must revoke.
const completeLogin = async (authenticate) => {
  const login = async () => {
    if (config.enable_oidc && session.exists()) {
      return;
    }
    const { username, token } = await authenticate();
    try {
      if (!username || !token || (config.enable_oidc && session.exists())) {
        throw new Error("Invalid login response");
      }
      await session.store(username, token);
    } catch (error) {
      if (token) {
        await accountApi.logout(token);
      }
      throw error;
    }
  };
  if (config.enable_oidc && navigator.locks) {
    await navigator.locks.request("ntfy-login", login);
  } else {
    await login();
  }
  fadeReload(routes.app);
};

const Login = () => {
  const { t } = useTranslation();
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [showPassword, setShowPassword] = useState(false);

  useEffect(() => {
    const params = new URLSearchParams(window.location.search);
    if (config.enable_oidc && params.get("oidc_error") === "1") {
      window.history.replaceState(null, "", routes.login);
      setError(t("login_oidc_failed"));
      return;
    }
    const ticket = params.get("oidc");
    if (!config.enable_oidc || !ticket || session.exists()) {
      return;
    }
    window.history.replaceState(null, "", routes.login);
    if (!navigator.locks) {
      setError(t("login_oidc_failed"));
      return;
    }
    setBusy(true);
    const finishLogin = async () => {
      const response = await fetch(accountOIDCFinishUrl(window.location.origin), {
        method: "POST",
        headers: { "X-OIDC-Login": ticket },
        redirect: "error",
      });
      if (!response.ok) {
        throw new Error("OIDC login failed");
      }
      return response.json();
    };
    completeLogin(finishLogin).catch(() => {
      setBusy(false);
      setError(t("login_oidc_failed"));
    });
  }, [t]);

  const handleSubmit = async (event) => {
    event.preventDefault();
    if (busy) {
      return;
    }
    setBusy(true);
    try {
      await completeLogin(() => accountApi.login({ username, password }));
    } catch (e) {
      setBusy(false);
      if (e instanceof UnauthorizedError) {
        setError(t("Login failed: Invalid username/email or password"));
      } else {
        setError(e.message);
      }
    }
  };
  if (!config.enable_login) {
    return (
      <AvatarBox>
        <Typography sx={{ typography: "h6" }}>{t("login_disabled")}</Typography>
      </AvatarBox>
    );
  }
  return (
    <AvatarBox>
      <Typography sx={{ typography: "h6" }}>{t("login_title")}</Typography>
      {config.enable_oidc && navigator.locks && (
        <Button fullWidth variant="outlined" disabled={busy} href={accountOIDCStartUrl(window.location.origin)} sx={{ mt: 2 }}>
          {t("login_oidc_button")}
        </Button>
      )}
      <Box component="form" onSubmit={handleSubmit} noValidate sx={{ mt: 1 }}>
        <TextField
          margin="dense"
          required
          fullWidth
          id="username"
          label={t("login_form_username_label")}
          name="username"
          value={username}
          onChange={(ev) => setUsername(ev.target.value.trim())}
          autoFocus
        />
        <TextField
          margin="dense"
          required
          fullWidth
          name="password"
          label={t("signup_form_password")}
          type={showPassword ? "text" : "password"}
          id="password"
          value={password}
          onChange={(ev) => setPassword(ev.target.value)}
          autoComplete="current-password"
          slotProps={{
            input: {
              endAdornment: (
                <InputAdornment position="end">
                  <IconButton
                    aria-label={t("signup_form_toggle_password_visibility")}
                    onClick={() => setShowPassword(!showPassword)}
                    onMouseDown={(ev) => ev.preventDefault()}
                    edge="end"
                  >
                    {showPassword ? <VisibilityOff /> : <Visibility />}
                  </IconButton>
                </InputAdornment>
              ),
            },
          }}
        />
        <Button type="submit" fullWidth variant="contained" disabled={busy || username === "" || password === ""} sx={{ mt: 2, mb: 2 }}>
          {t("login_form_button_submit")}
        </Button>
        {error && (
          <Box
            sx={{
              mb: 1,
              display: "flex",
              flexGrow: 1,
              justifyContent: "center",
            }}
          >
            <WarningAmberIcon color="error" sx={{ mr: 1 }} />
            <Typography sx={{ color: "error.main" }}>{error}</Typography>
          </Box>
        )}
        <Box sx={{ width: "100%" }}>
          {config.enable_reset_password && (
            <div style={{ float: "left" }}>
              <NavLink to={routes.passwordResetRequest} variant="body1">
                {t("login_link_forgot_password")}
              </NavLink>
            </div>
          )}
          {config.enable_signup && (
            <div style={{ float: "right" }}>
              <NavLink to={routes.signup} variant="body1">
                {t("login_link_signup")}
              </NavLink>
            </div>
          )}
        </Box>
      </Box>
      <LegalLinks sx={{ justifyContent: "center", mt: 2 }} />
    </AvatarBox>
  );
};

export default Login;
