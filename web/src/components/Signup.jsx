import * as React from "react";
import { useState } from "react";
import { TextField, Button, Box, Typography, InputAdornment, IconButton, FormControlLabel, Checkbox, Link } from "@mui/material";
import { NavLink } from "react-router-dom";
import { Trans, useTranslation } from "react-i18next";
import WarningAmberIcon from "@mui/icons-material/WarningAmber";
import Visibility from "@mui/icons-material/Visibility";
import VisibilityOff from "@mui/icons-material/VisibilityOff";
import accountApi from "../app/AccountApi";
import AvatarBox from "./AvatarBox";
import LegalLinks from "./LegalLinks";
import session from "../app/Session";
import routes from "./routes";
import { AccountActionLimitReachedError, UserExistsError } from "../app/errors";
import { fadeReload } from "../app/transition";

const Signup = () => {
  const { t } = useTranslation();
  const [error, setError] = useState("");
  const [username, setUsername] = useState("");
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [showPassword, setShowPassword] = useState(false);
  const [showConfirm, setShowConfirm] = useState(false);
  const [acceptTerms, setAcceptTerms] = useState(false);
  const [verifyEmail, setVerifyEmail] = useState("");
  const termsRequired = !!config.terms_url;
  const emailRequired = !!config.require_signup_email;
  const emailValid = /^[^\s,;]+@[^\s,;]+$/.test(email); // Same as the server's check

  const handleSubmit = async (event) => {
    event.preventDefault();
    const user = { username, password };
    try {
      await accountApi.create(user.username, user.password, email, termsRequired && acceptTerms);
      if (emailRequired) {
        // The account is created once the emailed link is opened, so there is nothing to log in to yet
        setVerifyEmail(email);
        return;
      }
      const { token, username: canonicalUsername } = await accountApi.login(user);
      console.log(`[Signup] User signup for user ${user.username} successful, logged in as ${canonicalUsername}`);
      await session.store(canonicalUsername, token);
      fadeReload(routes.app);
    } catch (e) {
      console.log(`[Signup] Signup for user ${user.username} failed`, e);
      if (e instanceof UserExistsError) {
        setError(t("signup_error_username_taken", { username: user.username }));
      } else if (e instanceof AccountActionLimitReachedError) {
        setError(t("signup_error_creation_limit_reached"));
      } else {
        setError(e.message);
      }
    }
  };

  if (!config.enable_signup) {
    return (
      <AvatarBox>
        <Typography sx={{ typography: "h6" }}>{t("signup_disabled")}</Typography>
      </AvatarBox>
    );
  }

  if (verifyEmail) {
    return (
      <AvatarBox>
        <Typography sx={{ typography: "h6" }}>{t("signup_verify_title")}</Typography>
        <Typography sx={{ mt: 1, mb: 4, textAlign: "center" }}>
          <Trans i18nKey="signup_verify_description" values={{ email: verifyEmail }} components={{ strong: <strong /> }} />
        </Typography>
        <LegalLinks sx={{ justifyContent: "center", mt: 2 }} />
      </AvatarBox>
    );
  }

  return (
    <AvatarBox>
      <Typography sx={{ typography: "h6" }}>{t("signup_title")}</Typography>
      <Box component="form" onSubmit={handleSubmit} noValidate sx={{ mt: 1 }}>
        <TextField
          margin="dense"
          required
          fullWidth
          id="username"
          label={t("signup_form_username")}
          name="username"
          value={username}
          onChange={(ev) => setUsername(ev.target.value.trim())}
          autoFocus
        />
        {(config.enable_emails || emailRequired) && (
          <TextField
            margin="dense"
            required={emailRequired}
            fullWidth
            id="email"
            label={emailRequired ? t("signup_form_email_required") : t("signup_form_email")}
            name="email"
            type="email"
            value={email}
            onChange={(ev) => setEmail(ev.target.value.trim())}
          />
        )}
        <TextField
          margin="dense"
          required
          fullWidth
          name="password"
          label={t("signup_form_password")}
          type={showPassword ? "text" : "password"}
          id="password"
          autoComplete="new-password"
          value={password}
          onChange={(ev) => setPassword(ev.target.value)}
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
        <TextField
          margin="dense"
          required
          fullWidth
          name="password"
          label={t("signup_form_confirm_password")}
          type={showConfirm ? "text" : "password"}
          id="confirm"
          autoComplete="new-password"
          value={confirm}
          onChange={(ev) => setConfirm(ev.target.value)}
          slotProps={{
            input: {
              endAdornment: (
                <InputAdornment position="end">
                  <IconButton
                    aria-label={t("signup_form_toggle_password_visibility")}
                    onClick={() => setShowConfirm(!showConfirm)}
                    onMouseDown={(ev) => ev.preventDefault()}
                    edge="end"
                  >
                    {showConfirm ? <VisibilityOff /> : <Visibility />}
                  </IconButton>
                </InputAdornment>
              ),
            },
          }}
        />
        {termsRequired && (
          <FormControlLabel
            sx={{ mt: 1 }}
            control={<Checkbox id="accept-terms" checked={acceptTerms} onChange={(ev) => setAcceptTerms(ev.target.checked)} />}
            label={
              <Trans
                i18nKey="signup_form_accept_terms"
                components={{
                  Link: <Link href={config.terms_url} target="_blank" rel="noopener noreferrer" />,
                }}
              />
            }
          />
        )}
        <Button
          type="submit"
          fullWidth
          variant="contained"
          disabled={
            username === "" || password === "" || password !== confirm || (termsRequired && !acceptTerms) || (emailRequired && !emailValid)
          }
          sx={{ mt: 2, mb: 2 }}
        >
          {t("signup_form_button_submit")}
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
      </Box>
      {config.enable_login && (
        <Typography sx={{ mb: 4 }}>
          <NavLink to={routes.login} variant="body1">
            {t("signup_already_have_account")}
          </NavLink>
        </Typography>
      )}
      <LegalLinks sx={{ justifyContent: "center", mt: 2 }} />
    </AvatarBox>
  );
};

export default Signup;
