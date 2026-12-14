// TG-4b (S-244-series): git registration helper tests. Mirrors the
// control-plane contract (validate.go GitConfigKeys/GitCeilingKeys,
// git_credentials_test.go payload shape): base_url only in
// endpoint_config; ceiling {repos_allow (required, non-empty),
// allow_push, rate_per_min?}; write-only bearer token in `auth`.
import { describe, expect, it } from "vitest";

import {
  buildGitGrantConstraints,
  buildGitResourcePayload,
  confirmCoversAgentBranches,
  emptyGitForm,
  GIT_AUTH_FIELDS,
  GIT_CONFIRM_PRESET,
  gitCeilingPreview,
  gitCeilingSummary,
  gitGrantConstraintsLabel,
  gitReposAllowText,
  refGlobMatch,
  validateGitForm,
  validatePushRefsConfirm,
  withConfirmPreset,
  type GitResourceForm,
} from "./gitResources";

function filledForm(overrides: Partial<GitResourceForm> = {}): GitResourceForm {
  return {
    ...emptyGitForm(),
    name: "gh-main",
    baseUrl: "https://github.com",
    reposAllow: "acme/*, ross/app",
    secrets: { token: "ghp_fake_TOKEN-do-not-use" },
    ...overrides,
  };
}

describe("emptyGitForm", () => {
  it("starts blank with push disabled", () => {
    const f = emptyGitForm();
    expect(f.name).toBe("");
    expect(f.allowPush).toBe(false);
    expect(f.secrets).toEqual({});
  });
});

describe("GIT_AUTH_FIELDS", () => {
  it("is a single secret bearer-token field", () => {
    expect(GIT_AUTH_FIELDS).toHaveLength(1);
    expect(GIT_AUTH_FIELDS[0].field).toBe("token");
    expect(GIT_AUTH_FIELDS[0].secret).toBe(true);
  });
});

describe("validateGitForm", () => {
  it("accepts a complete form", () => {
    expect(validateGitForm(filledForm())).toBeNull();
  });

  it("requires a name", () => {
    expect(validateGitForm(filledForm({ name: "  " }))).toBe("Name is required");
  });

  it("requires a base URL", () => {
    expect(validateGitForm(filledForm({ baseUrl: "" }))).toBe("Base URL is required");
  });

  it("rejects an unparseable base URL", () => {
    expect(validateGitForm(filledForm({ baseUrl: "not a url" }))).toBe("Base URL must be an absolute http(s) URL");
  });

  it("rejects non-http(s) protocols", () => {
    expect(validateGitForm(filledForm({ baseUrl: "ftp://github.com" }))).toBe("Base URL must be http(s)");
  });

  it("requires at least one repo pattern (default-deny)", () => {
    expect(validateGitForm(filledForm({ reposAllow: " , \n  , " }))).toContain("At least one repo pattern");
  });

  it("requires the bearer token", () => {
    expect(validateGitForm(filledForm({ secrets: { token: "  " } }))).toContain("is required");
  });

  it("rejects a non-positive-integer rate", () => {
    expect(validateGitForm(filledForm({ ratePerMin: "0" }))).toContain("not a positive integer");
    expect(validateGitForm(filledForm({ ratePerMin: "abc" }))).toContain("not a positive integer");
  });

  it("accepts a blank rate (no limit)", () => {
    expect(validateGitForm(filledForm({ ratePerMin: "" }))).toBeNull();
  });

  it("skips the token requirement when requireToken is false (edit without rotation)", () => {
    expect(validateGitForm(filledForm({ secrets: {} }), false)).toBeNull();
  });

  it("still enforces repos_allow when requireToken is false", () => {
    expect(validateGitForm(filledForm({ reposAllow: "", secrets: {} }), false)).toContain("At least one repo pattern");
  });
});

describe("buildGitResourcePayload", () => {
  it("builds the CP create body with trimmed fields and auth", () => {
    const payload = buildGitResourcePayload(
      filledForm({ name: "  gh-main  ", baseUrl: " https://github.com ", reposAllow: "acme/*\nross/app\n", secrets: { token: "  ghp_fake_TOKEN-do-not-use  " } }),
      true,
    );
    expect(payload.name).toBe("gh-main");
    expect(payload.endpoint_config).toEqual({ base_url: "https://github.com" });
    expect(payload.policy_ceiling).toEqual({ repos_allow: ["acme/*", "ross/app"], allow_push: false });
    expect(payload.auth).toEqual({ token: "ghp_fake_TOKEN-do-not-use" });
    expect(payload.risk_tier).toBe("medium");
    expect(payload.egress_class).toBe("public");
  });

  it("omits auth when includeAuth is false (edit without rotation)", () => {
    const payload = buildGitResourcePayload(filledForm(), false);
    expect(payload).not.toHaveProperty("auth");
  });

  it("includes allow_push true when toggled", () => {
    const payload = buildGitResourcePayload(filledForm({ allowPush: true }), true);
    expect((payload.policy_ceiling as { allow_push: boolean }).allow_push).toBe(true);
  });

  it("omits rate_per_min when blank and includes it when set", () => {
    const noRate = buildGitResourcePayload(filledForm(), true).policy_ceiling as Record<string, unknown>;
    expect(noRate).not.toHaveProperty("rate_per_min");
    const withRate = buildGitResourcePayload(filledForm({ ratePerMin: "30" }), true).policy_ceiling as Record<string, unknown>;
    expect(withRate.rate_per_min).toBe(30);
  });

  it("create (no stored resource) sends only the form's ceiling keys and the default tiers", () => {
    const explicit = buildGitResourcePayload(filledForm({ ratePerMin: "30" }), true, null);
    const implicit = buildGitResourcePayload(filledForm({ ratePerMin: "30" }), true);
    expect(explicit).toEqual(implicit);
    expect(explicit.policy_ceiling).toEqual({ repos_allow: ["acme/*", "ross/app"], allow_push: false, rate_per_min: 30 });
    expect(explicit.risk_tier).toBe("medium");
    expect(explicit.egress_class).toBe("public");
  });
});

// ADR-0025 PR 0: PATCH replaces the ceiling whole, so an edit must carry
// every stored ceiling key the form does not edit, and must not reset
// risk_tier / egress_class.
describe("buildGitResourcePayload on edit", () => {
  const stored = {
    policy_ceiling: {
      repos_allow: ["acme/*"],
      allow_push: true,
      push_refs_allow: ["refs/heads/agent/**"],
      push_refs_confirm: ["refs/heads/main"],
      rate_per_min: 30,
    },
    risk_tier: "high",
    egress_class: "internal",
  };

  it("keeps stored ceiling keys the form does not edit, including unknown ones", () => {
    const payload = buildGitResourcePayload(
      filledForm({
        reposAllow: "acme/*, ross/app",
        allowPush: true,
        pushRefsConfirm: "refs/heads/main",
        ratePerMin: "30",
        secrets: {},
      }),
      false,
      stored,
    );
    expect(payload.policy_ceiling).toEqual({
      repos_allow: ["acme/*", "ross/app"],
      allow_push: true,
      push_refs_allow: ["refs/heads/agent/**"],
      push_refs_confirm: ["refs/heads/main"],
      rate_per_min: 30,
    });
  });

  it("omits risk_tier and egress_class so PATCH keeps the stored values", () => {
    const payload = buildGitResourcePayload(filledForm({ secrets: {} }), false, stored);
    expect(payload).not.toHaveProperty("risk_tier");
    expect(payload).not.toHaveProperty("egress_class");
  });

  it("lets the form's own keys override the stored ceiling", () => {
    const ceiling = buildGitResourcePayload(
      filledForm({ reposAllow: "other/*", allowPush: false, ratePerMin: "5" }),
      true,
      stored,
    ).policy_ceiling as Record<string, unknown>;
    expect(ceiling.repos_allow).toEqual(["other/*"]);
    expect(ceiling.allow_push).toBe(false);
    expect(ceiling.rate_per_min).toBe(5);
    expect(ceiling.push_refs_allow).toEqual(["refs/heads/agent/**"]);
  });

  it("removes rate_per_min when the form clears it", () => {
    const ceiling = buildGitResourcePayload(
      filledForm({ ratePerMin: "", pushRefsConfirm: "refs/heads/main" }),
      false,
      stored,
    ).policy_ceiling as Record<string, unknown>;
    expect(ceiling).not.toHaveProperty("rate_per_min");
    expect(ceiling.push_refs_confirm).toEqual(["refs/heads/main"]);
  });

  it("does not mutate the stored ceiling", () => {
    const before = structuredClone(stored);
    buildGitResourcePayload(filledForm({ reposAllow: "x/*", ratePerMin: "" }), false, stored);
    expect(stored).toEqual(before);
  });

  it("tolerates a missing or malformed stored ceiling", () => {
    for (const policy_ceiling of [undefined, null, "nope", ["a"]]) {
      const payload = buildGitResourcePayload(filledForm(), false, { policy_ceiling });
      expect(payload.policy_ceiling).toEqual({ repos_allow: ["acme/*", "ross/app"], allow_push: false });
      expect(payload).not.toHaveProperty("risk_tier");
    }
  });
});

describe("buildGitResourcePayload repos_allow on edit", () => {
  const stored = { policy_ceiling: { repos_allow: ["acme/app,evil/*", " acme/x "], allow_push: false } };

  it("sends the stored array as is when the text is the prefill", () => {
    const payload = buildGitResourcePayload(
      filledForm({ reposAllow: gitReposAllowText(stored.policy_ceiling.repos_allow) }),
      false,
      stored,
    );
    expect((payload.policy_ceiling as Record<string, unknown>).repos_allow).toEqual(["acme/app,evil/*", " acme/x "]);
  });

  it("splits the text once it was edited", () => {
    const payload = buildGitResourcePayload(filledForm({ reposAllow: "acme/app, acme/y" }), false, stored);
    expect((payload.policy_ceiling as Record<string, unknown>).repos_allow).toEqual(["acme/app", "acme/y"]);
  });

  it("splits the text when the stored list is missing, empty or malformed", () => {
    for (const repos_allow of [undefined, [], ["a/*", 3]]) {
      const payload = buildGitResourcePayload(filledForm({ reposAllow: "a/*, b/*" }), false, {
        policy_ceiling: { repos_allow },
      });
      expect((payload.policy_ceiling as Record<string, unknown>).repos_allow).toEqual(["a/*", "b/*"]);
    }
  });
});

describe("gitReposAllowText", () => {
  it("joins string entries and ignores anything else", () => {
    expect(gitReposAllowText(["a/*", "b/c"])).toBe("a/*, b/c");
    expect(gitReposAllowText(["a/*", 1, null])).toBe("a/*");
    expect(gitReposAllowText(undefined)).toBe("");
    expect(gitReposAllowText("a/*")).toBe("");
  });
});

describe("gitCeilingPreview", () => {
  it("matches the payload ceiling for a valid form", () => {
    expect(gitCeilingPreview(filledForm({ ratePerMin: "30" }))).toBe(
      "repos: acme/*, ross/app · push: read-only · ≤ 30/min",
    );
  });

  it("never throws on an invalid rate and marks it", () => {
    for (const bad of ["abc", "0", "-1", "1.5"]) {
      expect(() => buildGitResourcePayload(filledForm({ ratePerMin: bad }), false)).toThrow();
      expect(gitCeilingPreview(filledForm({ ratePerMin: bad }), { policy_ceiling: { rate_per_min: 30 } })).toBe(
        "repos: acme/*, ross/app · push: read-only · rate: invalid",
      );
    }
  });

  it("shows the stored push-ref keys an edit keeps", () => {
    const existing = {
      policy_ceiling: { repos_allow: ["acme/*"], push_refs_allow: ["refs/heads/agent/**"], push_refs_confirm: ["refs/heads/main"] },
    };
    // The form owns push_refs_confirm (prefilled from the stored list).
    expect(gitCeilingPreview(filledForm({ pushRefsConfirm: "refs/heads/main" }), existing)).toBe(
      "repos: acme/*, ross/app · push: read-only · push refs: refs/heads/agent/** · approval for: refs/heads/main · no rate limit",
    );
  });
});

describe("gitCeilingSummary", () => {
  it("shows default-deny when no repos are allowed", () => {
    expect(gitCeilingSummary({})).toContain("none (default-deny)");
    expect(gitCeilingSummary(undefined)).toContain("read-only");
    expect(gitCeilingSummary(undefined)).toContain("no rate limit");
  });

  it("renders repos, push and rate", () => {
    const s = gitCeilingSummary({ repos_allow: ["acme/*"], allow_push: true, rate_per_min: 60 });
    expect(s).toContain("acme/*");
    expect(s).toContain("push: allowed");
    expect(s).toContain("≤ 60/min");
  });
});

// S-356: grant-level git constraint helpers.
describe("gitGrantConstraintsLabel", () => {
  it("returns empty for missing or non-object constraints", () => {
    expect(gitGrantConstraintsLabel(undefined)).toBe("");
    expect(gitGrantConstraintsLabel(null)).toBe("");
    expect(gitGrantConstraintsLabel({})).toBe("");
    expect(gitGrantConstraintsLabel([1, 2])).toBe("");
    expect(gitGrantConstraintsLabel("push")).toBe("");
  });

  it("renders push allowed with and without ref globs", () => {
    expect(gitGrantConstraintsLabel({ allow_push: true })).toBe("push allowed");
    expect(gitGrantConstraintsLabel({ allow_push: true, push_refs_allow: ["refs/heads/feat/**"] })).toBe(
      "push allowed (refs: refs/heads/feat/**)",
    );
    expect(gitGrantConstraintsLabel({ allow_push: true, push_refs_allow: ["a", "b"] })).toBe(
      "push allowed (refs: a, b)",
    );
  });

  it("renders explicit push block", () => {
    expect(gitGrantConstraintsLabel({ allow_push: false })).toBe("push blocked");
  });

  it("ignores unrelated constraint keys", () => {
    expect(gitGrantConstraintsLabel({ rate_per_min: 5 })).toBe("");
  });
});

describe("buildGitGrantConstraints", () => {
  it("returns undefined when nothing is set (no narrowing)", () => {
    expect(buildGitGrantConstraints(false, "")).toBeUndefined();
    expect(buildGitGrantConstraints(false, "  ")).toBeUndefined();
  });

  it("sets allow_push only", () => {
    expect(buildGitGrantConstraints(true, "")).toEqual({ allow_push: true });
  });

  it("sets push_refs_allow only when refs given", () => {
    expect(buildGitGrantConstraints(false, "refs/heads/feat/**, refs/heads/fix/**")).toEqual({
      push_refs_allow: ["refs/heads/feat/**", "refs/heads/fix/**"],
    });
  });

  it("combines both", () => {
    expect(buildGitGrantConstraints(true, "refs/heads/agent/**")).toEqual({
      allow_push: true,
      push_refs_allow: ["refs/heads/agent/**"],
    });
  });
});

// ADR-0025 PR 3 (S-420): the form edits push_refs_confirm.
describe("push_refs_confirm in the form", () => {
  const stored = { policy_ceiling: { repos_allow: ["acme/*"], push_refs_confirm: ["refs/heads/main", "refs/a,b"] } };

  it("sends the field's patterns on create, and none when it is empty", () => {
    const ceiling = (form: Partial<GitResourceForm>) =>
      buildGitResourcePayload(filledForm(form), true).policy_ceiling as Record<string, unknown>;
    expect(ceiling({ pushRefsConfirm: "refs/heads/main\nrefs/tags/**" }).push_refs_confirm).toEqual([
      "refs/heads/main",
      "refs/tags/**",
    ]);
    expect(ceiling({ pushRefsConfirm: "  " })).not.toHaveProperty("push_refs_confirm");
  });

  it("keeps the stored list as is when the field is untouched, and removes it when cleared", () => {
    const untouched = buildGitResourcePayload(
      filledForm({ pushRefsConfirm: gitReposAllowText(stored.policy_ceiling.push_refs_confirm) }),
      false,
      stored,
    ).policy_ceiling as Record<string, unknown>;
    expect(untouched.push_refs_confirm).toEqual(["refs/heads/main", "refs/a,b"]);

    const cleared = buildGitResourcePayload(filledForm({ pushRefsConfirm: "" }), false, stored)
      .policy_ceiling as Record<string, unknown>;
    expect(cleared).not.toHaveProperty("push_refs_confirm");

    const edited = buildGitResourcePayload(filledForm({ pushRefsConfirm: "refs/heads/release/**" }), false, stored)
      .policy_ceiling as Record<string, unknown>;
    expect(edited.push_refs_confirm).toEqual(["refs/heads/release/**"]);
  });

  it("validates the patterns before a save", () => {
    expect(validatePushRefsConfirm("")).toBeNull();
    expect(validatePushRefsConfirm("refs/heads/main, refs/tags/**")).toBeNull();
    expect(validatePushRefsConfirm("main")).toBe(
      'Approval pattern "main" must be a full ref, for example refs/heads/main',
    );
    expect(validatePushRefsConfirm("/main")).toContain("refs/heads/main");
    expect(validatePushRefsConfirm(Array.from({ length: 33 }, (_, i) => `refs/heads/b${i}`).join(","))).toBe(
      "At most 32 approval patterns are allowed",
    );
    expect(validatePushRefsConfirm(`refs/heads/${"x".repeat(250)}`)).toContain("longer than 256 bytes");
    expect(validateGitForm(filledForm({ pushRefsConfirm: "main" }))).toContain("must be a full ref");
    expect(validateGitForm(filledForm({ pushRefsConfirm: "refs/heads/main" }))).toBeNull();
  });

  it("adds the preset patterns it does not hold yet", () => {
    expect(withConfirmPreset("")).toBe(GIT_CONFIRM_PRESET.join(", "));
    expect(withConfirmPreset("refs/heads/dev, refs/heads/main")).toBe(
      "refs/heads/dev, refs/heads/main, refs/heads/master, refs/heads/release/**, refs/tags/**",
    );
    expect(withConfirmPreset(GIT_CONFIRM_PRESET.join("\n"))).toBe(GIT_CONFIRM_PRESET.join(", "));
  });

  it("matches refs like the gateway's glob", () => {
    expect(refGlobMatch("refs/heads/main", "refs/heads/main")).toBe(true);
    expect(refGlobMatch(" refs/heads/main ", "refs/heads/main")).toBe(true);
    expect(refGlobMatch("refs/heads/main", "refs/heads/mainline")).toBe(false);
    expect(refGlobMatch("refs/tags/**", "refs/tags/v1/rc")).toBe(true);
    expect(refGlobMatch("refs/tags/**", "refs/tags/")).toBe(false);
    expect(refGlobMatch("refs/heads/release/*", "refs/heads/release/1.2")).toBe(true);
    expect(refGlobMatch("refs/heads/release/*", "refs/heads/release/1/2")).toBe(false);
    expect(refGlobMatch("refs/heads/rel-*-x", "refs/heads/rel-1-x")).toBe(true);
    expect(refGlobMatch("refs/heads/rel-*-x", "refs/heads/rel-1-y")).toBe(false);
    expect(refGlobMatch("refs/heads/a*a", "refs/heads/a")).toBe(false);
    expect(refGlobMatch("refs/heads/*/main", "refs/heads/x/dev")).toBe(false);
  });

  it("warns when a pattern covers the agents' task branches", () => {
    expect(confirmCoversAgentBranches("")).toBe(false);
    expect(confirmCoversAgentBranches(GIT_CONFIRM_PRESET.join(","))).toBe(false);
    expect(confirmCoversAgentBranches("refs/heads/**")).toBe(true);
    expect(confirmCoversAgentBranches("refs/heads/main, refs/heads/skquad/**")).toBe(true);
    expect(confirmCoversAgentBranches("refs/heads/skquad/*/*")).toBe(true);
    expect(confirmCoversAgentBranches("refs/heads/skquad/*")).toBe(false);
  });

  it("shows the field's patterns in the preview", () => {
    expect(gitCeilingPreview(filledForm({ pushRefsConfirm: "refs/heads/main" }))).toContain(
      "approval for: refs/heads/main",
    );
  });
});
