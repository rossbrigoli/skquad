package domain

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateEgressHost(t *testing.T) {
	t.Parallel()
	ok := []string{"registry.npmjs.org", "pypi.org", "*.example.com", "xn--bcher-kva.example", "a-b.example.io"}
	for _, h := range ok {
		require.NoError(t, ValidateEgressHost(h), h)
	}
	bad := map[string]string{
		"*":                              "bare *",
		"*.com":                          "at least two labels",
		"localhost":                      "full public host name",
		"npm":                            "full public host name",
		"https://pypi.org":               "without scheme",
		"pypi.org:443":                   "without scheme",
		"pypi.org/simple":                "without scheme",
		"user@pypi.org":                  "without scheme",
		"10.0.0.1":                       "IP addresses",
		"1.2.3.4":                        "IP addresses",
		"[::1]":                          "without scheme",
		"foo.*.example.com":              "leading *.",
		"*.*.example.com":                "leading *.",
		"api.svc":                        "internal names",
		"db.cluster.local":               "internal names",
		"printer.local":                  "internal names",
		"metadata.internal":              "internal names",
		"-bad.example.com":               "not a valid host name",
		"bad_.example.com":               "not a valid host name",
		"bücher.example":                 "not a valid host name",
		"a..example.com":                 "not a valid host name",
		strings.Repeat("a", 64) + ".com": "not a valid host name",
	}
	for h, want := range bad {
		err := ValidateEgressHost(NormaliseEgressHost(h))
		require.Error(t, err, h)
		require.Contains(t, err.Error(), want, h)
	}
}

func TestCanonicalSquadEgress(t *testing.T) {
	t.Parallel()
	got := CanonicalSquadEgress(SquadEgress{Hosts: []string{" PyPI.org. ", "pypi.org", "", "files.pythonhosted.org"}})
	require.Equal(t, []string{"pypi.org", "files.pythonhosted.org"}, got.Hosts)
	require.NotNil(t, got.Allow)
	require.Equal(t, SquadEgressETag(got), SquadEgressETag(SquadEgress{Hosts: []string{"pypi.org", "files.pythonhosted.org"}}))
	require.NotEqual(t, SquadEgressETag(got), SquadEgressETag(SquadEgress{}))
}

func TestEgressHostWarnings(t *testing.T) {
	t.Parallel()
	for _, h := range []string{"github.com", "api.github.com", "raw.githubusercontent.com", "*.githubusercontent.com", "*.amazonaws.com", "my-bucket.s3.amazonaws.com", "*.googleapis.com"} {
		_, warnings := ValidateSquadEgress(SquadEgress{Hosts: []string{h}}, SquadEgress{})
		require.Len(t, warnings, 1, h)
		require.Contains(t, warnings[0], "a token the agent obtains reaches this host directly", h)
	}
	for _, h := range []string{"registry.npmjs.org", "pypi.org", "*.crates.io", "notgithub.com"} {
		errs, warnings := ValidateSquadEgress(SquadEgress{Hosts: []string{h}}, SquadEgress{})
		require.Empty(t, errs, h)
		require.Empty(t, warnings, h)
	}
}

func TestValidateSquadEgressGrants(t *testing.T) {
	t.Parallel()
	private := []string{"10.0.0.0/8", "10.1.2.0/24", "172.16.0.0/12", "172.20.0.0/16", "192.168.1.10/32", "100.64.0.0/10", "fd00::/8"}
	for _, c := range private {
		errs, warnings := ValidateSquadEgress(SquadEgress{Allow: []EgressGrant{{CIDR: c, Ports: []int{5432}}}}, SquadEgress{})
		require.Empty(t, errs, c)
		require.Empty(t, warnings, c)
	}
	// Containment, not overlap: a range that contains private space is
	// public.
	public := []string{"0.0.0.0/0", "8.8.8.8/32", "10.0.0.0/7", "172.0.0.0/8", "::/0", "2001:db8::/32"}
	for _, c := range public {
		errs, _ := ValidateSquadEgress(SquadEgress{Allow: []EgressGrant{{CIDR: c}}}, SquadEgress{})
		require.Len(t, errs, 1, c)
		require.Contains(t, errs[0], "not wholly inside a private range", c)
	}
	invalid := map[string]EgressGrant{
		"invalid cidr":          {CIDR: "10.0.0.0"},
		"host bits set":         {CIDR: "10.0.0.1/24"},
		"must be a cidr inside": {CIDR: "10.0.0.0/24", Except: []string{"10.0.1.0/28"}},
		"out of range":          {CIDR: "10.0.0.0/24", Ports: []int{0}},
		"description longer":    {CIDR: "10.0.0.0/24", Description: strings.Repeat("x", 201)},
	}
	for want, g := range invalid {
		errs, _ := ValidateSquadEgress(SquadEgress{Allow: []EgressGrant{g}}, SquadEgress{})
		require.NotEmpty(t, errs, want)
		require.Contains(t, strings.Join(errs, ";"), want)
	}
}

func TestStoredPublicGrantStaysWithWarning(t *testing.T) {
	t.Parallel()
	stored := SquadEgress{Allow: []EgressGrant{{CIDR: "8.8.8.0/24", Ports: []int{53}}}}
	// Kept as stored, with a new private grant and a host added.
	next := SquadEgress{Hosts: []string{"pypi.org"}, Allow: []EgressGrant{{CIDR: "8.8.8.0/24", Ports: []int{53}}, {CIDR: "10.0.0.0/24"}}}
	errs, warnings := ValidateSquadEgress(next, stored)
	require.Empty(t, errs)
	require.Len(t, warnings, 1)
	require.Contains(t, warnings[0], "stop working in a later release")
	// Changing it (another port) makes it a new grant: refused.
	changed := SquadEgress{Allow: []EgressGrant{{CIDR: "8.8.8.0/24", Ports: []int{443}}}}
	errs, _ = ValidateSquadEgress(changed, stored)
	require.Len(t, errs, 1)
	require.Equal(t, []string{PublicEgressGrantWarning(0, "8.8.8.0/24")}, SquadEgressWarnings(stored))
}

func TestValidateSquadEgressLimits(t *testing.T) {
	t.Parallel()
	hosts := make([]string, MaxEgressHosts+1)
	for i := range hosts {
		hosts[i] = "h" + strings.Repeat("x", i%5) + string(rune('a'+i%26)) + ".example" + string(rune('a'+i/26)) + ".com"
	}
	errs, _ := ValidateSquadEgress(SquadEgress{Hosts: hosts}, SquadEgress{})
	require.Contains(t, strings.Join(errs, ";"), "at most")
}

func TestOperatingModelWithEgress(t *testing.T) {
	t.Parallel()
	raw := json.RawMessage(`{"board":{"columns":[]},"egress":{"allow":[{"cidr":"10.0.0.0/8"}]}}`)
	out, err := OperatingModelWithEgress(raw, SquadEgress{Hosts: []string{"pypi.org"}})
	require.NoError(t, err)
	var model map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(out, &model))
	require.JSONEq(t, `{"columns":[]}`, string(model["board"]))
	require.JSONEq(t, `{"hosts":["pypi.org"],"allow":[]}`, string(model["egress"]))
	got, err := SquadEgressFromOperatingModel(out)
	require.NoError(t, err)
	require.Equal(t, []string{"pypi.org"}, got.Hosts)

	out, err = OperatingModelWithEgress(raw, SquadEgress{})
	require.NoError(t, err)
	require.JSONEq(t, `{"board":{"columns":[]}}`, string(out))
	got, err = SquadEgressFromOperatingModel(out)
	require.NoError(t, err)
	require.True(t, got.IsEmpty())

	_, err = OperatingModelWithEgress(json.RawMessage(`[1]`), SquadEgress{})
	require.Error(t, err)
}
