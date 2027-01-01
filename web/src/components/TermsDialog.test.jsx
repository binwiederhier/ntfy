import { afterEach, describe, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import config from "../app/config";
import { TERMS_STATE } from "../app/Terms";
import { formatDateTime } from "../app/utils";
import AccountContext from "./AccountContext";
import TermsDialog from "./TermsDialog";

const translation = vi.hoisted(() => ({ calls: [] }));

vi.mock("react-router-dom", () => ({
  useLocation: () => ({ pathname: "/" }),
  useNavigate: () => () => {},
}));

vi.mock("react-i18next", () => ({
  useTranslation: () => ({ t: (key) => key }),
  Trans: ({ i18nKey, values }) => {
    translation.calls.push({ i18nKey, values });
    return (
      <span>
        {i18nKey} {values?.date}
      </span>
    );
  },
}));

vi.mock("@mui/material", () => {
  const Wrapper = ({ children }) => <div>{children}</div>;
  return {
    Button: Wrapper,
    Dialog: ({ open, children }) => (open ? <div>{children}</div> : null),
    DialogContent: Wrapper,
    DialogContentText: Wrapper,
    DialogTitle: Wrapper,
    Link: Wrapper,
  };
});

vi.mock("./DialogFooter", () => ({ default: ({ children }) => <div>{children}</div> }));
vi.mock("./PrefCache", () => ({ usePrefCache: () => ({ dateFormat: "iso", timeFormat: undefined }) }));

const renderDialog = (state) =>
  renderToStaticMarkup(
    <AccountContext.Provider value={{ account: { role: "user" }, setAccount: () => {} }}>
      <TermsDialog state={state} onUpdate={() => {}} />
    </AccountContext.Provider>,
  );

afterEach(() => {
  delete config.terms_accept_deadline;
  translation.calls.length = 0;
});

describe("TermsDialog", () => {
  it.each([undefined, null])("does not crash when the deadline is %s", (deadline) => {
    if (deadline === undefined) {
      delete config.terms_accept_deadline;
    } else {
      config.terms_accept_deadline = deadline;
    }
    expect(() => renderDialog(TERMS_STATE.ACCEPTED)).not.toThrow();
    const html = renderDialog(TERMS_STATE.DUE);
    expect(html).toContain("terms_dialog_description");
    expect(html).not.toContain("terms_dialog_description_deadline");
  });

  it("renders when the server has no deadline", () => {
    config.terms_accept_deadline = 0;
    expect(() => renderDialog(TERMS_STATE.ACCEPTED)).not.toThrow();
  });

  it("shows a configured deadline", () => {
    const deadline = Date.UTC(2099, 0, 1) / 1000;
    config.terms_accept_deadline = deadline;
    renderDialog(TERMS_STATE.DUE);
    expect(translation.calls).toEqual([
      {
        i18nKey: "terms_dialog_description_deadline",
        values: { date: formatDateTime(deadline, "iso", undefined) },
      },
    ]);
  });
});
