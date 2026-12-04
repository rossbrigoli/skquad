// S-332: pure path/format helpers for the Workspace explorer.
import { describe, expect, it } from "vitest";

import {
  formatWorkspaceMtime,
  formatWorkspaceSize,
  joinWorkspacePath,
  workspaceBaseName,
  workspaceCrumbs,
  workspaceDirName,
} from "./workspacePaths";

describe("joinWorkspacePath", () => {
  it("joins under the root without leading slashes", () => {
    expect(joinWorkspacePath("", "notes")).toBe("notes");
    expect(joinWorkspacePath("notes", "a.txt")).toBe("notes/a.txt");
  });
  it("normalizes stray slashes on both sides", () => {
    expect(joinWorkspacePath("/notes/", "/a.txt")).toBe("notes/a.txt");
  });
});

describe("dirname/basename/crumbs", () => {
  it("splits paths for the UI", () => {
    expect(workspaceDirName("notes/a.txt")).toBe("notes");
    expect(workspaceDirName("a.txt")).toBe("");
    expect(workspaceBaseName("notes/a.txt")).toBe("a.txt");
    expect(workspaceBaseName("notes/")).toBe("notes");
    expect(workspaceCrumbs("notes/2026")).toEqual(["notes", "2026"]);
    expect(workspaceCrumbs("")).toEqual([]);
  });
});

describe("formatWorkspaceSize", () => {
  it("formats bytes up to GB", () => {
    expect(formatWorkspaceSize(0)).toBe("0 B");
    expect(formatWorkspaceSize(1023)).toBe("1023 B");
    expect(formatWorkspaceSize(2048)).toBe("2.0 KB");
    expect(formatWorkspaceSize(5 * 1024 * 1024)).toBe("5.0 MB");
    expect(formatWorkspaceSize(3500 * 1024 * 1024)).toBe("3.4 GB");
    expect(formatWorkspaceSize(2000 * 1024 * 1024 * 1024 * 1024)).toBe("2000 TB");
  });
});

describe("formatWorkspaceMtime", () => {
  it("passes through empty and unparseable values", () => {
    expect(formatWorkspaceMtime("")).toBe("");
    expect(formatWorkspaceMtime("not-a-date")).toBe("not-a-date");
  });
  it("renders an RFC3339 timestamp", () => {
    expect(formatWorkspaceMtime("2026-12-04T00:00:00Z")).not.toBe("");
  });
});
