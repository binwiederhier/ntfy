import * as React from "react";
import { useContext, useEffect, useState } from "react";
import { Box, Link } from "@mui/material";
import { useTranslation } from "react-i18next";
import accountApi, { Role } from "../app/AccountApi";
import AccountContext from "./AccountContext";

// Footer with links to the server's terms of service, privacy policy and legal notice (imprint), for the
// URLs the server has set; some jurisdictions (e.g. Germany) require them to be always visible.
// The server version is the last entry, if one is passed in.
const Footer = (props) => {
  const { t } = useTranslation();
  const links = [
    { url: config.terms_url, label: t("legal_links_terms") },
    { url: config.privacy_url, label: t("legal_links_privacy") },
    { url: config.legal_notice_url, label: t("legal_links_legal_notice") },
  ].filter((link) => link.url);
  if (links.length === 0 && !props.version) {
    return null;
  }
  return (
    <Box
      component={links.length > 0 ? "nav" : "div"}
      aria-label={links.length > 0 ? t("legal_links_label") : undefined}
      sx={{ display: "flex", flexWrap: "wrap", columnGap: 2, rowGap: 0.5, typography: "caption", color: "text.secondary", ...props.sx }}
    >
      {links.map((link) => (
        <Link
          key={link.url}
          href={link.url}
          target="_blank"
          rel="noopener noreferrer"
          color="text.secondary"
          underline="hover"
          // Keep visited links gray: the global a:visited rule in app.css would otherwise turn them green
          sx={{ "&:visited:not(:hover)": { color: "text.secondary" } }}
        >
          {link.label}
        </Link>
      ))}
      {props.version && <span>{t("nav_version", { version: props.version })}</span>}
    </Box>
  );
};

// Fetches the server version for admins, and returns "" for anyone else; the version is only
// shown to admins, so that instances cannot be scanned for a specific version
export const useVersion = () => {
  const account = useContext(AccountContext)?.account;
  const [version, setVersion] = useState("");
  const isAdmin = account?.role === Role.ADMIN;

  useEffect(() => {
    if (!isAdmin) {
      setVersion("");
      return;
    }
    (async () => {
      try {
        setVersion(await accountApi.version());
      } catch (e) {
        // Not worth a logout, even if unauthorized: the account sync does that if the session is invalid
        console.log(`[Footer] Error fetching server version`, e);
      }
    })();
  }, [isAdmin]);

  return version;
};

export default Footer;
