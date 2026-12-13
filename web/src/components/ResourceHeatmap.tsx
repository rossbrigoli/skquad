// S-400: calls per agent (rows) and resource (columns) over the window, as
// a table so it reads with a screen reader and copies cleanly. Both axes use
// full names. Cell shade is one hue from light to dark (a sequential scale,
// square-root buckets) and every non-empty cell also prints its count, so
// colour never carries the number alone.

import { heatLevel, type ResourceHeatmap as HeatmapModel } from "../lib/resourceMetering";

export function ResourceHeatmap({ heat, windowLabel }: { readonly heat: HeatmapModel; readonly windowLabel: string }) {
  return (
    <div className="heatmap">
      <div className="heatmap-scroll">
        <table className="heatmap-table">
          <caption className="sr-only">Calls per agent and resource, {windowLabel}</caption>
          <thead>
            <tr>
              <th scope="col" className="heatmap-corner">
                Agent
              </th>
              {heat.resources.map((r) => (
                <th key={r.id} scope="col" className="heatmap-col">
                  <span className="heatmap-name">{r.name}</span>
                  <span className="heatmap-detail">{r.detail}</span>
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {heat.agents.map((a) => (
              <tr key={a.id || "none"}>
                <th scope="row" className="heatmap-row">
                  <span className="heatmap-name">{a.name}</span>
                  {a.detail ? <span className="heatmap-detail">{a.detail}</span> : null}
                </th>
                {heat.resources.map((r) => {
                  const value = heat.calls[a.id]?.[r.id] ?? 0;
                  const level = heatLevel(value, heat.max);
                  return (
                    <td
                      key={r.id}
                      className={`heatmap-cell heat-${level}`}
                      title={`${a.name} → ${r.name}: ${value.toLocaleString("en-US")} ${value === 1 ? "call" : "calls"}`}
                    >
                      {value > 0 ? value.toLocaleString("en-US") : <span className="sr-only">0</span>}
                    </td>
                  );
                })}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      <div className="heatmap-scale" aria-hidden="true">
        <span>Fewer calls</span>
        {[1, 2, 3, 4, 5].map((level) => (
          <span key={level} className={`heatmap-swatch heat-${level}`} />
        ))}
        <span>More calls</span>
      </div>
    </div>
  );
}
