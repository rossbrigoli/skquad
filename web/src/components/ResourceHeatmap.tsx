// S-400: calls per agent (rows) and resource (columns) over the window, as
// a table so it reads with a screen reader and copies cleanly. Both axes use
// full names. Cell shade is one hue from light to dark (a sequential scale,
// square-root buckets) and every non-empty cell also prints its count, so
// colour never carries the number alone.
//
// S-416 (Costs board): neutral ink shades, names only on both axes (the
// squad and the resource type are in each name's tooltip and in the table
// below), and the section's description explains the shading in place of a
// scale strip.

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
                <th key={r.id} scope="col" className="heatmap-col" title={r.detail ? `${r.name} · ${r.detail}` : undefined}>
                  {r.name}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {heat.agents.map((a) => (
              <tr key={a.id || "none"}>
                <th scope="row" className="heatmap-row" title={a.detail ? `${a.name} · ${a.detail}` : undefined}>
                  {a.name}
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
    </div>
  );
}
