import * as React from "react";
import { useContext, useEffect, useState } from "react";
import { Button, Dialog, DialogContent, DialogContentText, DialogTitle, Link } from "@mui/material";
import { Trans, useTranslation } from "react-i18next";
import { useLocation, useNavigate } from "react-router-dom";
import accountApi from "../app/AccountApi";
import session from "../app/Session";
import terms, { TERMS_STATE } from "../app/Terms";
import { formatDateTime } from "../app/utils";
import AccountContext from "./AccountContext";
import DialogFooter from "./DialogFooter";
import { usePrefCache } from "./PrefCache";
import routes from "./routes";

/**
 * Asks users who have not accepted the server's current terms of service to do so. The dialog can be
 * dismissed, and comes back with the next page load. For users with an account, it stays after the
 * deadline until the terms are accepted. Only one page remains usable: the account page for logged-in
 * users, e.g. to delete the account, and the settings for users who did not log in, but saved their
 * credentials (props.savedUser), to remove those.
 */
const TermsDialog = (props) => {
  const { t } = useTranslation();
  const { account, setAccount } = useContext(AccountContext);
  const { dateFormat, timeFormat } = usePrefCache();
  const { pathname } = useLocation();
  const navigate = useNavigate();
  const [dismissed, setDismissed] = useState(false);
  const [accepting, setAccepting] = useState(false);
  const [error, setError] = useState("");
  const { savedUser } = props;
  const hasAccount = session.exists() || !!savedUser;
  const overdue = props.state === TERMS_STATE.OVERDUE;
  const overdueRoute = savedUser ? routes.settings : routes.account;

  // An error or a dismissal from before the deadline does not carry over
  useEffect(() => {
    setDismissed(false);
    setError("");
  }, [props.state]);

  const redirectingToLogin = config.require_login && !session.exists();
  const open = props.state !== TERMS_STATE.ACCEPTED && !redirectingToLogin && !(overdue ? pathname === overdueRoute : dismissed);

  const handleAccept = async () => {
    setAccepting(true);
    try {
      if (hasAccount) {
        await accountApi.acceptTerms(savedUser);
      } else {
        terms.acceptAnonymously();
      }
    } catch (e) {
      console.log(`[TermsDialog] Accepting the terms failed`, e);
      setError(t("terms_dialog_error"));
      setAccepting(false);
      if (savedUser) {
        props.onUpdate(); // The credentials may not be valid anymore, which makes the user anonymous
      }
      return;
    }
    if (overdue) {
      window.location.reload(); // Subscriptions were cut off, so start over
      return;
    }
    setAccepting(false);
    if (session.exists()) {
      setAccount({ ...account, terms_accepted: Math.floor(Date.now() / 1000) });
    } else if (savedUser) {
      setDismissed(true); // Until the account is fetched again
    }
    props.onUpdate();
  };

  return (
    <Dialog
      open={open}
      onClose={overdue ? undefined : () => setDismissed(true)}
      maxWidth="sm"
      fullWidth
      aria-labelledby="terms-dialog-title"
      aria-describedby="terms-dialog-description"
    >
      <DialogTitle id="terms-dialog-title">{t("terms_dialog_title")}</DialogTitle>
      <DialogContent>
        <DialogContentText id="terms-dialog-description">
          <Trans
            i18nKey={overdue ? "terms_dialog_description_overdue" : "terms_dialog_description"}
            components={{
              Link: <Link href={config.terms_url} target="_blank" rel="noopener noreferrer" />,
            }}
          />
          {!overdue && hasAccount && config.terms_accept_deadline > 0 && (
            <> {t("terms_dialog_deadline", { date: formatDateTime(config.terms_accept_deadline, dateFormat, timeFormat) })}</>
          )}
        </DialogContentText>
      </DialogContent>
      <DialogFooter status={error}>
        {!overdue && <Button onClick={() => setDismissed(true)}>{t("terms_dialog_button_later")}</Button>}
        {overdue && (
          <Button onClick={() => navigate(overdueRoute)}>
            {savedUser ? t("terms_dialog_button_settings") : t("terms_dialog_button_account")}
          </Button>
        )}
        <Button onClick={handleAccept} disabled={accepting}>
          {t("terms_dialog_button_accept")}
        </Button>
      </DialogFooter>
    </Dialog>
  );
};

export default TermsDialog;
