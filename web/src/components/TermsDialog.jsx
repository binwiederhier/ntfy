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

const dayMillis = 24 * 60 * 60 * 1000;

/**
 * Tells users what happens if they do not accept the terms, and by when. This is only rendered while
 * the dialog is open, so the deadline is not formatted for the many users who never see it.
 */
const TermsDialogDescription = (props) => {
  const { t } = useTranslation();
  const { dateFormat, timeFormat } = usePrefCache();
  const { overdue, savedUser } = props;
  const deadline = terms.deadline();
  const daysLeft = Math.floor((deadline * 1000 - Date.now()) / dayMillis);

  let description = "terms_dialog_description";
  if (overdue) {
    description = savedUser ? "terms_dialog_description_overdue_saved_user" : "terms_dialog_description_overdue";
  } else if (deadline) {
    description = "terms_dialog_description_deadline";
  }

  return (
    <>
      <DialogContentText>
        <Trans
          i18nKey={description}
          values={{ date: deadline ? formatDateTime(deadline, dateFormat, timeFormat) : "" }}
          components={{
            Link: <Link href={config.terms_url} target="_blank" rel="noopener noreferrer" />,
          }}
        />
        {/* Users from the server config cannot delete their account */}
        {overdue && !savedUser && !props.provisioned && <> {t("terms_dialog_delete_account")}</>}
      </DialogContentText>
      {!overdue && deadline > 0 && (
        <DialogContentText sx={{ mt: 2 }}>
          {daysLeft > 0 ? t("terms_dialog_days_left", { count: daysLeft }) : t("terms_dialog_last_day")}
        </DialogContentText>
      )}
    </>
  );
};

/**
 * Asks users who have not accepted the server's current terms of service to do so. The dialog can be
 * dismissed, and comes back with the next page load. After the deadline, it stays until the terms are
 * accepted. Only one page remains usable: the account page for logged-in users, e.g. to delete the
 * account, and the settings for users who did not log in, but saved their credentials
 * (props.savedUser), to remove those.
 */
const TermsDialog = (props) => {
  const { t } = useTranslation();
  const { account, setAccount } = useContext(AccountContext);
  const { pathname } = useLocation();
  const navigate = useNavigate();
  const [dismissed, setDismissed] = useState(false);
  const [accepting, setAccepting] = useState(false);
  const [error, setError] = useState("");
  const { savedUser } = props;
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
      await accountApi.acceptTerms(savedUser);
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
      setAccount({ ...account, terms_accepted: config.terms_last_updated });
    } else {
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
      <DialogContent id="terms-dialog-description">
        <TermsDialogDescription overdue={overdue} savedUser={savedUser} provisioned={account?.provisioned} />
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
