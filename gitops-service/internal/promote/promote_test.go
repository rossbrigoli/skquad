package promote

import (
	"strings"
	"testing"

	"github.com/rossbrigoli/skquad/gitops-service/internal/authn"
	"github.com/rossbrigoli/skquad/gitops-service/internal/config"
)

const valuesFile = `helm:
  values: |
    image:
      apiServer:
        tag: "0.1.388"
      operator:
        tag: "0.1.388"
      toolGateway:
        tag: "0.1.390"
      web:
        tag: "0.1.388"
`

func TestApplyTagEdit(t *testing.T) {
	out, err := ApplyTagEdit([]byte(valuesFile), "toolGateway", "0.1.413")
	if err != nil {
		t.Fatalf("edit: %v", err)
	}
	got := string(out)
	if !strings.Contains(got, `toolGateway:
        tag: "0.1.413"`) {
		t.Fatalf("tag not rewritten:\n%s", got)
	}
	// Everything else untouched.
	if !strings.Contains(got, `apiServer:
        tag: "0.1.388"`) {
		t.Fatal("other keys must not change")
	}
	// Re-applying the same tag is a no-op (caller maps to no_change).
	out2, _ := ApplyTagEdit(out, "toolGateway", "0.1.413")
	if string(out2) != got {
		t.Fatal("idempotency broken")
	}
}

func TestApplyTagEditErrors(t *testing.T) {
	if _, err := ApplyTagEdit([]byte(valuesFile), "nope", "x"); err == nil {
		t.Error("missing key must error")
	}
	dup := valuesFile + "    toolGateway:\n      tag: \"1\"\n"
	if _, err := ApplyTagEdit([]byte(dup), "toolGateway", "x"); err == nil {
		t.Error("ambiguous key must error")
	}
	noTag := "    toolGateway:\n    web:\n      tag: \"1\"\n"
	if _, err := ApplyTagEdit([]byte(noTag), "toolGateway", "x"); err == nil {
		t.Error("key without tag line must error")
	}
}

func testValidator() *Validator {
	comps := map[string]config.Component{
		"tool-gateway": {File: "apps/app-skquad.yaml", Key: "toolGateway", AutoMerge: true},
		"web":          {File: "apps/app-skquad.yaml", Key: "web", AutoMerge: false},
	}
	return NewValidator(comps, config.Limits{MaxPerHourPerPrincipal: 3})
}

func principal(allow ...string) *authn.Principal {
	return &authn.Principal{ID: "sherlock", TokenSHA256: "x", ComponentsAllow: allow, Active: true}
}

func principalID(id string, allow ...string) *authn.Principal {
	p := principal(allow...)
	p.ID = id
	return p
}

func TestValidatePolicy(t *testing.T) {
	v := testValidator()
	cases := []struct {
		name string
		p    *authn.Principal
		req  Request
		code string // "" = allowed
	}{
		{"allow", principal("tool-gateway"), Request{Component: "tool-gateway", Tag: "0.1.413"}, ""},
		{"unknown component", principal("tool-gateway"), Request{Component: "argocd", Tag: "1"}, CodeUnknownComponent},
		{"principal not allowed", principal("web"), Request{Component: "tool-gateway", Tag: "1"}, CodeComponentDenied},
		{"empty allowlist denies", principal(), Request{Component: "tool-gateway", Tag: "1"}, CodeComponentDenied},
		{"bad tag", principal("tool-gateway"), Request{Component: "tool-gateway", Tag: "bad tag!"}, CodeInvalidTag},
		{"empty tag", principal("tool-gateway"), Request{Component: "tool-gateway"}, CodeInvalidTag},
		{"digest rejected", principal("tool-gateway"), Request{Component: "tool-gateway", Digest: "sha256:aa"}, CodeDigestUnsupported},
	}
	for _, tc := range cases {
		dec := v.Validate(tc.p, tc.req)
		if tc.code == "" && !dec.Allowed {
			t.Errorf("%s: expected allow, got %s", tc.name, dec.Code)
		}
		if tc.code != "" && dec.Code != tc.code {
			t.Errorf("%s: expected %s, got %s", tc.name, tc.code, dec.Code)
		}
	}
}

func TestRateLimit(t *testing.T) {
	v := testValidator()
	p := principal("tool-gateway")
	for i := 0; i < 3; i++ {
		if dec := v.Validate(p, Request{Component: "tool-gateway", Tag: "1"}); !dec.Allowed {
			t.Fatalf("request %d should pass", i)
		}
	}
	if dec := v.Validate(p, Request{Component: "tool-gateway", Tag: "1"}); dec.Code != CodeRateLimited {
		t.Fatalf("4th request should be rate limited, got %s", dec.Code)
	}
	// Other principals unaffected.
	if dec := v.Validate(principalID("other", "tool-gateway"), Request{Component: "tool-gateway", Tag: "1"}); !dec.Allowed {
		t.Fatalf("other principal must not share the quota, got %s", dec.Code)
	}
}
