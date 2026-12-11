// S-349 (UI-2): ssh registration helper tests — the client-side mirror
// of the control-plane ssh contract (validateSSHConfig / validateSSHCeiling):
// ssh_user + known_hosts required, hosts_allow REQUIRED (default-deny),
// cert_ttl 15..60, sessions <= 16, timeout <= 300, static key only for
// static_key mode, host_groups JSON parsing.
import { describe, expect, it } from "vitest";

import {
  buildSshResourcePayload,
  emptySshForm,
  parseHostGroupsJson,
  sshCeilingSummary,
  validateSshForm,
} from "./sshResources";

function form(overrides: Partial<ReturnType<typeof emptySshForm>> = {}) {
  return { ...emptySshForm(), ...overrides };
}

const base = {
  name: "prod",
  sshUser: "sre",
  knownHosts: "prod-web-1 ssh-ed25519 AAAAfake",
  hostsAllow: "prod-web-*",
};

describe("validateSshForm", () => {
  it("accepts a minimal CA-mode form (no secret needed)", () => {
    expect(validateSshForm(form(base))).toBeNull();
  });

  it("requires name, ssh_user and known_hosts", () => {
    expect(validateSshForm(form({ ...base, name: "" }))).toMatch(/Name/);
    expect(validateSshForm(form({ ...base, sshUser: "" }))).toMatch(/SSH user/);
    expect(validateSshForm(form({ ...base, knownHosts: "  " }))).toMatch(/known_hosts/);
  });

  it("requires hosts_allow — default-deny", () => {
    expect(validateSshForm(form({ ...base, hostsAllow: "" }))).toMatch(/host pattern/);
  });

  it("requires the static key only in static_key mode", () => {
    expect(validateSshForm(form({ ...base, authMode: "static_key" }))).toMatch(/private key/i);
    expect(
      validateSshForm(form({ ...base, authMode: "static_key", secrets: { private_key_pem: "-----BEGIN" } })),
    ).toBeNull();
    // edit-without-rotation skips the requirement
    expect(validateSshForm(form({ ...base, authMode: "static_key" }), false)).toBeNull();
  });

  it("enforces the numeric bounds (port, ttl, sessions, timeout)", () => {
    expect(validateSshForm(form({ ...base, port: "70000" }))).toMatch(/65535/);
    expect(validateSshForm(form({ ...base, certTtl: "5" }))).toMatch(/15 and 60/);
    expect(validateSshForm(form({ ...base, certTtl: "61" }))).toMatch(/15 and 60/);
    expect(validateSshForm(form({ ...base, maxSessions: "17" }))).toMatch(/<= 16/);
    expect(validateSshForm(form({ ...base, execTimeout: "301" }))).toMatch(/<= 300/);
    expect(validateSshForm(form({ ...base, port: "2222" }))).toBeNull();
  });

  it("rejects malformed host-groups JSON", () => {
    expect(validateSshForm(form({ ...base, hostGroupsJson: "nope" }))).toMatch(/JSON/);
    expect(
      validateSshForm(form({ ...base, hostGroupsJson: '{ "web": { "hosts": [], "tier": "high" } }' })),
    ).toMatch(/non-empty hosts/);
    expect(
      validateSshForm(form({ ...base, hostGroupsJson: '{ "web": { "hosts": ["h"], "tier": "gold" } }' })),
    ).toMatch(/tier/);
  });
});

describe("parseHostGroupsJson", () => {
  it("returns undefined for empty input", () => {
    expect(parseHostGroupsJson("  ")).toBeUndefined();
  });

  it("parses the ceiling shape", () => {
    expect(parseHostGroupsJson('{ "web": { "hosts": ["prod-web-1"], "tier": "high" } }')).toEqual({
      web: { hosts: ["prod-web-1"], tier: "high" },
    });
  });
});

describe("buildSshResourcePayload", () => {
  it("builds the CA-mode create body (no auth, high tier, internal egress)", () => {
    const payload = buildSshResourcePayload(form(base), true);
    expect(payload.endpoint_config).toEqual({
      ssh_user: "sre",
      known_hosts: "prod-web-1 ssh-ed25519 AAAAfake",
      auth_mode: "ca",
    });
    expect(payload.policy_ceiling).toEqual({ hosts_allow: ["prod-web-*"] });
    expect(payload.risk_tier).toBe("high");
    expect(payload.egress_class).toBe("internal");
    expect(payload).not.toHaveProperty("auth");
  });

  it("sends the write-only key only for static_key mode", () => {
    const p = buildSshResourcePayload(
      form({ ...base, authMode: "static_key", secrets: { private_key_pem: "-----FAKE PEM-----" } }),
      true,
    );
    expect(p.auth).toEqual({ private_key_pem: "-----FAKE PEM-----" });
    const ca = buildSshResourcePayload(form({ ...base, secrets: { private_key_pem: "-----FAKE PEM-----" } }), true);
    expect(ca).not.toHaveProperty("auth"); // CA mode never carries a secret
  });

  it("omits unset optional ceiling fields and includes set ones", () => {
    const payload = buildSshResourcePayload(
      form({
        ...base,
        port: "2222",
        hostsDeny: "prod-canary-*",
        commandAllow: "kubectl get *\njournalctl *",
        certTtl: "30",
        maxSessions: "4",
        execTimeout: "120",
        hostGroupsJson: '{ "web": { "hosts": ["prod-web-1"], "tier": "high" } }',
      }),
      false,
    );
    expect(payload.endpoint_config).toMatchObject({ port: 2222 });
    expect(payload.policy_ceiling).toEqual({
      hosts_allow: ["prod-web-*"],
      hosts_deny: ["prod-canary-*"],
      command_allow: ["kubectl get *", "journalctl *"],
      cert_ttl_minutes: 30,
      max_concurrent_sessions: 4,
      exec_timeout_seconds: 120,
      host_groups: { web: { hosts: ["prod-web-1"], tier: "high" } },
    });
  });
});

describe("sshCeilingSummary", () => {
  it("renders defaults for an empty ceiling", () => {
    expect(sshCeilingSummary(undefined)).toContain("none (default-deny)");
    expect(sshCeilingSummary(undefined)).toContain("cert TTL 15m (default)");
  });

  it("renders set fields and group count", () => {
    const s = sshCeilingSummary({
      hosts_allow: ["prod-*"],
      hosts_deny: ["prod-canary-*"],
      cert_ttl_minutes: 30,
      exec_timeout_seconds: 120,
      host_groups: { web: { hosts: ["a"], tier: "high" }, db: { hosts: ["b"], tier: "medium" } },
    });
    expect(s).toContain("hosts: prod-*");
    expect(s).toContain("deny: prod-canary-*");
    expect(s).toContain("cert TTL 30m");
    expect(s).toContain("exec ≤ 120s");
    expect(s).toContain("2 host groups");
  });
});

// Coverage completion (post-merge gate): numeric-bound and host-group
// shape branches.
describe("validateSshForm bounds (coverage)", () => {
  it("rejects over-cap sessions and exec timeout", () => {
    expect(validateSshForm(form({ ...base, maxSessions: "17" }))).toMatch(/<= 16/);
    expect(validateSshForm(form({ ...base, execTimeout: "301" }))).toMatch(/<= 300/);
    expect(validateSshForm(form({ ...base, port: "70000" }))).toMatch(/<= 65535/);
    expect(validateSshForm(form({ ...base, certTtl: "10" }))).toMatch(/between 15 and 60/);
  });

  it("surfaces numeric parse failures as messages", () => {
    expect(validateSshForm(form({ ...base, port: "not-a-number" }))).toMatch(/Port/i);
  });
});

describe("parseHostGroupsJson shapes (coverage)", () => {
  it("rejects non-object payloads and non-object groups", () => {
    expect(parseHostGroupsJson("")).toBeUndefined();
    expect(() => parseHostGroupsJson("[1,2]")).toThrow(/JSON object/);
    expect(() => parseHostGroupsJson('{"web": "nope"}')).toThrow(/must be an object/);
    expect(parseHostGroupsJson('{"web": {"hosts": ["a*"], "tier": "high"}}')).toEqual({
      web: { hosts: ["a*"], tier: "high" },
    });
  });
});
