// S-332: saveWorkspaceBlob needs a DOM (anchor click + object URL), so
// it lives in the dom project rather than the node suite.
import { afterEach, describe, expect, it, vi } from "vitest";

import { saveWorkspaceBlob } from "./workspaceApi";

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("saveWorkspaceBlob", () => {
  it("clicks a temporary anchor to download the blob", () => {
    const create = vi.fn(() => "blob:tmp");
    const revoke = vi.fn();
    vi.stubGlobal("URL", { ...URL, createObjectURL: create, revokeObjectURL: revoke });
    const clicked: string[] = [];
    const realClick = HTMLAnchorElement.prototype.click;
    HTMLAnchorElement.prototype.click = function (this: HTMLAnchorElement) {
      clicked.push(this.download);
    };
    saveWorkspaceBlob("report.md", new Blob(["x"]));
    HTMLAnchorElement.prototype.click = realClick;

    expect(create).toHaveBeenCalled();
    expect(revoke).toHaveBeenCalledWith("blob:tmp");
    expect(clicked).toEqual(["report.md"]);
  });
});
