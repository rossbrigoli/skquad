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

  it("refuses an upstream that is not http or https", () => {
    expect(() => devApiRewrites({ NODE_ENV: "development", SKQUAD_API_BASE_URL: "file:///etc/passwd" })).toThrow(
      /http or https/,
    );
    expect(() => devApiRewrites({ NODE_ENV: "development", SKQUAD_API_BASE_URL: "not a url" })).toThrow(/not a URL/);
  });

  it("never checks the upstream of a production build", () => {
    expect(devApiRewrites({ NODE_ENV: "production", SKQUAD_API_BASE_URL: "file:///etc/passwd" })).toEqual([]);
  });

  it("adds nothing without an upstream", () => {
    expect(devApiRewrites({ NODE_ENV: "development" })).toEqual([]);
    expect(devApiRewrites({ NODE_ENV: "development", SKQUAD_API_BASE_URL: "  " })).toEqual([]);
  });

  it("trims trailing slashes in linear time", () => {
    expect(devApiRewrites({ NODE_ENV: "development", SKQUAD_API_BASE_URL: " http://x:8080/// " })).toEqual([
      { source: "/api/v1/:path*", destination: "http://x:8080/:path*" },
    ]);
    const many = "http://x" + "/".repeat(200_000) + "a";
    const start = performance.now();
    expect(devApiRewrites({ NODE_ENV: "development", SKQUAD_API_BASE_URL: many })[0].destination).toBe(
      `${many}/:path*`,
    );
    expect(performance.now() - start).toBeLessThan(1000);
  });
});
