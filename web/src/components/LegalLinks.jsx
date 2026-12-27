import * as React from "react";
import { Box, Link } from "@mui/material";
import { useTranslation } from "react-i18next";

// Links to the server's terms of service, privacy policy and legal notice (imprint), for the
// URLs the server has set; some jurisdictions (e.g. Germany) require them to be always visible
const LegalLinks = (props) => {
  const { t } = useTranslation();
  const links = [
    { url: config.terms_url, label: t("legal_links_terms") },
    { url: config.privacy_url, label: t("legal_links_privacy") },
    { url: config.legal_notice_url, label: t("legal_links_legal_notice") },
  ].filter((link) => link.url);
  if (links.length === 0) {
    return null;
  }
  return (
    <Box
      component="nav"
      aria-label={t("legal_links_label")}
      sx={{ display: "flex", flexWrap: "wrap", columnGap: 2, rowGap: 0.5, typography: "caption", ...props.sx }}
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
    </Box>
  );
};

export default LegalLinks;
