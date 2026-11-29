import type { AuthExpiredEvent } from "../lib/api";
import { BrandLogo } from "./BrandLogo";

export type NoticeTone = "good" | "warn" | "danger";

export function BrandLockup(props: { subtitle: string; compact?: boolean }) {
  return (
    <div className={props.compact ? "brand brand-compact" : "brand"}>
      <BrandLogo className="brand-mark" />
      <div>
        <div className="brand-name">Codex Remote</div>
        <div className="brand-sub">{props.subtitle}</div>
      </div>
    </div>
  );
}

export function Toast(props: { tone: NoticeTone; message: string }) {
  return (
    <div className={`toast ${props.tone}`} role="status">
      {props.message}
    </div>
  );
}

export function AuthExpiredBanner(props: { event: AuthExpiredEvent | null }) {
  if (!props.event) {
    return null;
  }
  return (
    <div className="notice-banner danger auth-expired-banner" role="alert">
      <span>{props.event.message}</span>
      <button
        className="secondary-button"
        type="button"
        onClick={() => window.location.reload()}
      >
        刷新页面
      </button>
    </div>
  );
}
