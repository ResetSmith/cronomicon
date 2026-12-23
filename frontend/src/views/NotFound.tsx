import { Link, useLocation } from "react-router-dom";
import { c } from "../theme";

/** NotFound is what an address the app does not mount draws (2.7.2). It drew
 * nothing at all, which twice hid a wrong link of the app's own. */
export function NotFound() {
  const { pathname } = useLocation();
  return (
    <div
      role="status"
      style={{
        padding: "48px 24px",
        textAlign: "center",
        border: `1px dashed ${c.borderStrong}`,
        borderRadius: c.radiusSurface,
        background: c.panel,
        color: c.textSec,
        fontSize: c.fontBody,
      }}
    >
      <div style={{ color: c.text, fontWeight: 600, marginBottom: 6 }}>There is no page at this address.</div>
      <div style={{ fontSize: c.fontSm }}>
        <span style={{ fontFamily: c.mono, overflowWrap: "anywhere" }}>{pathname}</span> may be mistyped, or an old link. Go to the{" "}
        <Link to="/" style={{ color: c.primary, fontWeight: 600 }}>
          Dashboard
        </Link>
        .
      </div>
    </div>
  );
}
