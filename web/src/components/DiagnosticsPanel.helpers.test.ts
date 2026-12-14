import { describe, expect, it } from "vitest";
import { bulkNote, listView } from "./DiagnosticsPanel";

// S-422: helpers split out of DiagnosticsPanel (Sonar cognitive complexity).
describe("listView", () => {
  it("shows loading only before the first answer", () => {
    expect(listView(true, false, 0, false)).toBe("loading");
    expect(listView(false, false, 0, false)).toBe("none");
  });
  it("shows the all-delivered state only without a server filter", () => {
    expect(listView(false, true, 0, false)).toBe("delivered");
    expect(listView(true, true, 0, false)).toBe("delivered");
    expect(listView(false, true, 0, true)).toBe("list");
  });
  it("shows the list when messages loaded", () => {
    expect(listView(false, true, 3, false)).toBe("list");
  });
});

describe("bulkNote", () => {
  it("reports a full success", () => {
    expect(bulkNote("Replay", { total: 2, succeeded: 2, failed: 0, failedIds: [] })).toBe("Replayed 2 messages.");
  });
  it("reports partial failure", () => {
    expect(bulkNote("Delete", { total: 3, succeeded: 2, failed: 1, failedIds: ["c"] })).toBe(
      "Deleted 2 of 3; 1 message failed.",
    );
  });
});
