import type { ReactNode } from "react";

// MetricTile: one figure card. S-399: `action` sits beside the label (the
// Cost card's range picker) and `children` render under the sub line.
export function MetricTile({
  label,
  value,
  sub,
  attention = false,
  action,
  children,
}: {
  readonly label: string;
  readonly value: string | number;
  readonly sub?: ReactNode;
  readonly attention?: boolean;
  readonly action?: ReactNode;
  readonly children?: ReactNode;
}) {
  return (
    <article className={attention ? "card metric attention" : "card metric"}>
      {action ? (
        <div className="metric-head">
          <span className="metric-label">{label}</span>
          {action}
        </div>
      ) : (
        <span className="metric-label">{label}</span>
      )}
      <strong className="metric-value">{value}</strong>
      {sub ? <span className="metric-sub">{sub}</span> : null}
      {children}
    </article>
  );
}
