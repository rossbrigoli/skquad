import type { ReactNode } from "react";
import styles from "./Loading.module.css";

// Use the mark alone inside controls with their own status semantics.
export function LoadingMark() {
  return <span className={styles.mark} aria-hidden="true" />;
}

// Use the same mark for full sections, inline progress and icon-only controls.
export function Loading({
  block = false,
  compact = false,
  label = "Loading…",
  hint,
  children,
}: {
  readonly block?: boolean;
  readonly compact?: boolean;
  readonly label?: string;
  readonly hint?: string;
  readonly children?: ReactNode;
}) {
  if (block) {
    return (
      <div className={`empty-state ${styles.block}`} role="status">
        <LoadingMark />
        <span className="empty-title">{children ?? label}</span>
        {hint ? <span>{hint}</span> : null}
      </div>
    );
  }
  return (
    <span className={styles.inline} role="status" aria-label={compact ? label : undefined}>
      <LoadingMark />
      {compact ? null : children ?? label}
    </span>
  );
}
