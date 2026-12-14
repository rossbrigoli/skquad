import { describe, expect, it } from "vitest";
import { devApiRewrites } from "./devApiRewrites";

describe("devApiRewrites (S-394)", () => {
  it("forwards /api/v1 to SKQUAD_API_BASE_URL under next dev", () => {
    expect(
      devApiRewrites({ NODE_ENV: "development", SKQUAD_API_BASE_URL: "http://127.0.0.1:8080/api/v1/" }),
    ).toEqual([{ source: "/api/v1/:path*", destination: "http://127.0.0.1:8080/api/v1/:path*" }]);
  });

  it("adds nothing to a production build", () => {
    expect(devApiRewrites({ NODE_ENV: "production", SKQUAD_API_BASE_URL: "http://127.0.0.1:8080/api/v1" })).toEqual([]);
  });

  it("adds nothing without an upstream", () => {
    expect(devApiRewrites({ NODE_ENV: "development" })).toEqual([]);
    expect(devApiRewrites({ NODE_ENV: "development", SKQUAD_API_BASE_URL: "  " })).toEqual([]);
  });
});
