import { afterEach, describe, expect, it, vi } from "vitest";

import {
  DRIFT_REPORTS_PATH,
  driftedRowCount,
  fetchDriftReports,
  shortRev,
  type DriftReportRow,
  type DriftReportsResponse,
} from "./driftReports";
import * as api from "./api";

// S-353 — logic-layer tests for the drift-reports admin read wrapper.

vi.mock("./api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./api")>();
  return {
    ...actual,
    apiGet: vi.fn(),
  };
});

function row(overrides: Partial<DriftReportRow> = {}): DriftReportRow {
  return {
    id: "r-1",
    resource_id: "res-1",
    resource_name: "web-servers",
    host_group: "web",
    playbook: "site.yml",
    git_rev: "0123456789abcdef0123456789abcdef01234567",
    checked_at: "2026-12-11T02:00:00Z",
    drifted_hosts: [],
    in_sync: true,
    ...overrides,
  };
}

function resp(overrides: Partial<DriftReportsResponse> = {}): DriftReportsResponse {
  return { latest: [], recent: [], history_limit: 50, ...overrides };
}

afterEach(() => {
  vi.clearAllMocks();
});

describe("fetchDriftReports", () => {
  it("hits the admin drift-reports endpoint with the token", async () => {
    const payload = resp({ latest: [row()] });
    vi.mocked(api.apiGet).mockResolvedValueOnce(payload);
    const out = await fetchDriftReports("tok");
    expect(api.apiGet).toHaveBeenCalledWith(DRIFT_REPORTS_PATH, "tok");
    expect(DRIFT_REPORTS_PATH).toBe("/admin/drift-reports");
    expect(out.latest).toHaveLength(1);
  });

  it("propagates transport errors", async () => {
    vi.mocked(api.apiGet).mockRejectedValueOnce(new Error("boom"));
    await expect(fetchDriftReports("tok")).rejects.toThrow("boom");
  });
});

describe("driftedRowCount", () => {
  it("counts only drifted status rows", () => {
    expect(driftedRowCount(null)).toBe(0);
    expect(driftedRowCount(resp())).toBe(0);
    expect(
      driftedRowCount(
        resp({
          latest: [
            row({ id: "a", in_sync: true }),
            row({ id: "b", in_sync: false, drifted_hosts: ["h1"] }),
            row({ id: "c", in_sync: false, drifted_hosts: ["h2"] }),
          ],
        }),
      ),
    ).toBe(2);
  });
});

describe("shortRev", () => {
  it("shortens full SHAs and leaves short strings alone", () => {
    expect(shortRev("0123456789abcdef0123456789abcdef01234567")).toBe("0123456");
    expect(shortRev("abc123")).toBe("abc123");
    expect(shortRev("")).toBe("");
  });
});
