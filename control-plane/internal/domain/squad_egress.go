package domain

// ADR-0029 D3 and D6: a squad's egress settings, stored in the squad's
// operating model under "egress" and mirrored to the Squad resource as
// spec.operatingModel.egress.
//
//   - hosts: the host names the squad's agents may reach through the
//     shared http-proxy. An exact name or a "*.suffix" wildcard (subdomains
//     only, as the proxy matches them); never a bare "*", an IP literal or
//     an internal name. Hosts that serve or accept arbitrary content are
//     allowed with a warning.
//   - allow: direct CIDR grants rendered into the squad's
//     allow-granted-egress NetworkPolicy. A new or changed grant must lie
//     wholly inside a private range (RFC 1918, CGNAT, IPv6 ULA); a public
//     grant that is already stored is kept, with a warning, until the
//     release that stops rendering it.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strings"
)

const (
	// MaxEgressHosts bounds a squad's host list.
	MaxEgressHosts = 100
	// MaxEgressGrants bounds a squad's CIDR grants.
	MaxEgressGrants = 50
	// maxEgressDescription bounds a grant's description.
	maxEgressDescription = 200
	// maxEgressExcept bounds one grant's except list.
	maxEgressExcept = 20
	// maxEgressPorts bounds one grant's port list.
	maxEgressPorts = 20
)

// SquadEgress is the "egress" object of a squad's operating model.
type SquadEgress struct {
	Hosts []string      `json:"hosts"`
	Allow []EgressGrant `json:"allow"`
}

// EgressGrant is one direct CIDR grant. The field names match the
// operator's skquadv1.EgressGrant, which renders it.
type EgressGrant struct {
	CIDR        string   `json:"cidr"`
	Except      []string `json:"except,omitempty"`
	Ports       []int    `json:"ports,omitempty"`
	Description string   `json:"description,omitempty"`
}

// EgressPreset is a named set of hosts the UI and API offer.
type EgressPreset struct {
	ID    string   `json:"id"`
	Label string   `json:"label"`
	Hosts []string `json:"hosts"`
}

// EgressPresets are the package registries ADR-0029 D3 names.
var EgressPresets = []EgressPreset{
	{ID: "npm", Label: "npm", Hosts: []string{"registry.npmjs.org"}},
	{ID: "pypi", Label: "PyPI", Hosts: []string{"pypi.org", "files.pythonhosted.org"}},
	{ID: "go", Label: "Go modules", Hosts: []string{"proxy.golang.org", "sum.golang.org"}},
	{ID: "crates", Label: "crates.io", Hosts: []string{"crates.io", "index.crates.io", "static.crates.io"}},
}

// egressContentDomains serve or accept arbitrary content: a host equal to
// one, or under one, gets a warning (ADR-0029 D3).
var egressContentDomains = []string{
	"github.com", "githubusercontent.com", "api.github.com", "gist.github.com",
	"gitlab.com", "bitbucket.org", "codeberg.org",
	"pastebin.com", "paste.ee", "hastebin.com", "transfer.sh", "file.io",
	"amazonaws.com", "storage.googleapis.com", "blob.core.windows.net",
	"r2.cloudflarestorage.com", "dropbox.com", "dropboxusercontent.com",
	"drive.google.com", "docs.google.com",
}

// egressInternalSuffixes are names the proxy can never reach (it serves
// public addresses only) or that would name a platform service.
var egressInternalSuffixes = []string{
	"localhost", "local", "internal", "svc", "cluster.local", "home.arpa", "arpa", "lan", "intranet", "corp",
}

// egressPrivateRanges are the ranges a new direct grant must lie within.
var egressPrivateRanges = mustParseCIDRs(
	"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "fc00::/7",
)

func mustParseCIDRs(cidrs ...string) []*net.IPNet {
	out := make([]*net.IPNet, 0, len(cidrs))
	for _, c := range cidrs {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			panic(err)
		}
		out = append(out, n)
	}
	return out
}

// SquadEgressFromOperatingModel reads the "egress" object of an operating
// model. A model without one, or an empty model, has empty egress.
func SquadEgressFromOperatingModel(raw json.RawMessage) (SquadEgress, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return CanonicalSquadEgress(SquadEgress{}), nil
	}
	var model struct {
		Egress *SquadEgress `json:"egress"`
	}
	if err := json.Unmarshal(raw, &model); err != nil {
		return SquadEgress{}, fmt.Errorf("operating_model: %w", err)
	}
	if model.Egress == nil {
		return CanonicalSquadEgress(SquadEgress{}), nil
	}
	return CanonicalSquadEgress(*model.Egress), nil
}

// NormaliseEgressHost lower-cases a host entry and drops surrounding space
// and a trailing dot, as the proxy does before matching.
func NormaliseEgressHost(h string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
}

// CanonicalSquadEgress normalises hosts, drops duplicates (first one
// wins) and turns nil lists into empty ones, so equal settings have equal
// JSON and ETags.
func CanonicalSquadEgress(e SquadEgress) SquadEgress {
	hosts := make([]string, 0, len(e.Hosts))
	for _, h := range e.Hosts {
		n := NormaliseEgressHost(h)
		if n == "" || slices.Contains(hosts, n) {
			continue
		}
		hosts = append(hosts, n)
	}
	allow := make([]EgressGrant, 0, len(e.Allow))
	for _, g := range e.Allow {
		g.CIDR = strings.TrimSpace(g.CIDR)
		g.Description = strings.TrimSpace(g.Description)
		allow = append(allow, g)
	}
	return SquadEgress{Hosts: hosts, Allow: allow}
}

// IsEmpty reports whether the settings grant nothing.
func (e SquadEgress) IsEmpty() bool {
	return len(e.Hosts) == 0 && len(e.Allow) == 0
}

// SquadEgressETag is a strong validator over the canonical settings.
func SquadEgressETag(e SquadEgress) string {
	body, _ := json.Marshal(CanonicalSquadEgress(e))
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// ValidateSquadEgress checks next against the stored settings. Errors
// refuse the write; warnings do not. A grant equal to a stored one is
// "unchanged" and may stay public (ADR-0029 D6).
func ValidateSquadEgress(next, current SquadEgress) (errs, warnings []string) {
	next = CanonicalSquadEgress(next)
	if len(next.Hosts) > MaxEgressHosts {
		errs = append(errs, fmt.Sprintf("at most %d hosts", MaxEgressHosts))
	}
	for _, h := range next.Hosts {
		if err := ValidateEgressHost(h); err != nil {
			errs = append(errs, err.Error())
			continue
		}
		if w := egressHostWarning(h); w != "" {
			warnings = append(warnings, w)
		}
	}
	if len(next.Allow) > MaxEgressGrants {
		errs = append(errs, fmt.Sprintf("at most %d direct grants", MaxEgressGrants))
	}
	current = CanonicalSquadEgress(current)
	for i, g := range next.Allow {
		gErrs, public := validateEgressGrant(i, g)
		errs = append(errs, gErrs...)
		if len(gErrs) > 0 || !public {
			continue
		}
		if slices.ContainsFunc(current.Allow, func(c EgressGrant) bool { return egressGrantEqual(c, g) }) {
			warnings = append(warnings, PublicEgressGrantWarning(i, g.CIDR))
			continue
		}
		errs = append(errs, fmt.Sprintf("allow[%d]: %s is not wholly inside a private range (10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16, 100.64.0.0/10, fc00::/7); reach internet hosts through the host list", i, g.CIDR))
	}
	return errs, warnings
}

// PublicEgressGrantWarning is the warning for a stored public grant.
func PublicEgressGrantWarning(i int, cidr string) string {
	return fmt.Sprintf("allow[%d]: %s is a public range; it still works for now, but public ranges stop working in a later release (ADR-0029 D6): move this traffic to the host list", i, cidr)
}

// SquadEgressWarnings returns the warnings for stored settings (every
// public grant is unchanged by definition).
func SquadEgressWarnings(e SquadEgress) []string {
	_, warnings := ValidateSquadEgress(e, e)
	if warnings == nil {
		return []string{}
	}
	return warnings
}

// ValidateEgressHost checks one normalised host entry.
func ValidateEgressHost(h string) error {
	switch {
	case h == "*":
		return fmt.Errorf("host %q: a bare * would allow every host", h)
	case strings.ContainsAny(h, "/:@?#[] \t"):
		return fmt.Errorf("host %q: give a host name only, without scheme, port or path", h)
	}
	name, wildcard := strings.CutPrefix(h, "*.")
	if strings.Contains(name, "*") {
		return fmt.Errorf("host %q: a wildcard is allowed only as a leading *. (for example *.example.com)", h)
	}
	if err := validateDNSName(name); err != nil {
		return fmt.Errorf("host %q: %w", h, err)
	}
	if isNumericLabel(name[strings.LastIndex(name, ".")+1:]) {
		return fmt.Errorf("host %q: IP addresses are not allowed; the proxy matches host names", h)
	}
	if !strings.Contains(name, ".") {
		if wildcard {
			return fmt.Errorf("host %q: a wildcard needs at least two labels after *. (for example *.example.com)", h)
		}
		return fmt.Errorf("host %q: give a full public host name (for example registry.npmjs.org)", h)
	}
	for _, s := range egressInternalSuffixes {
		if name == s || strings.HasSuffix(name, "."+s) {
			return fmt.Errorf("host %q: internal names cannot be reached through the proxy", h)
		}
	}
	return nil
}

func validateDNSName(name string) error {
	if name == "" || len(name) > 253 {
		return fmt.Errorf("not a valid host name")
	}
	for _, label := range strings.Split(name, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return fmt.Errorf("not a valid host name")
		}
		for _, c := range label {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return fmt.Errorf("not a valid host name (use letters, digits and hyphens; punycode for other scripts)")
			}
		}
	}
	return nil
}

func isNumericLabel(label string) bool {
	return label != "" && strings.Trim(label, "0123456789") == ""
}

// egressHostWarning names a host that serves or accepts arbitrary content.
func egressHostWarning(h string) string {
	name, wildcard := strings.CutPrefix(h, "*.")
	for _, d := range egressContentDomains {
		under := name == d || strings.HasSuffix(name, "."+d)
		covers := wildcard && strings.HasSuffix(d, "."+name)
		if under || covers {
			return fmt.Sprintf("host %q serves or accepts arbitrary content (%s): a token the agent obtains reaches this host directly, outside the platform's git and API grants, and the agent can send data there or fetch code from it", h, d)
		}
	}
	return ""
}

// validateEgressGrant checks one grant; public reports a valid CIDR that
// is not wholly inside a private range.
func validateEgressGrant(i int, g EgressGrant) (errs []string, public bool) {
	ip, network, err := net.ParseCIDR(g.CIDR)
	if err != nil {
		return []string{fmt.Sprintf("allow[%d]: invalid cidr %q", i, g.CIDR)}, false
	}
	if !ip.Equal(network.IP) {
		errs = append(errs, fmt.Sprintf("allow[%d]: %s has host bits set; use %s", i, g.CIDR, network.String()))
	}
	if len(g.Except) > maxEgressExcept {
		errs = append(errs, fmt.Sprintf("allow[%d]: at most %d except entries", i, maxEgressExcept))
	}
	for _, ex := range g.Except {
		exIP, exNet, err := net.ParseCIDR(ex)
		if err != nil || !cidrWithin(exIP, exNet, network) {
			errs = append(errs, fmt.Sprintf("allow[%d]: except %q must be a cidr inside %s", i, ex, g.CIDR))
		}
	}
	if len(g.Ports) > maxEgressPorts {
		errs = append(errs, fmt.Sprintf("allow[%d]: at most %d ports", i, maxEgressPorts))
	}
	for _, p := range g.Ports {
		if p < 1 || p > 65535 {
			errs = append(errs, fmt.Sprintf("allow[%d]: port %d out of range", i, p))
		}
	}
	if len(g.Description) > maxEgressDescription {
		errs = append(errs, fmt.Sprintf("allow[%d]: description longer than %d characters", i, maxEgressDescription))
	}
	public = !slices.ContainsFunc(egressPrivateRanges, func(r *net.IPNet) bool { return cidrWithin(network.IP, network, r) })
	return errs, public
}

// cidrWithin reports whether the network (ip, n) lies wholly inside r.
func cidrWithin(ip net.IP, n, r *net.IPNet) bool {
	if n == nil || r == nil || !r.Contains(ip) {
		return false
	}
	nOnes, nBits := n.Mask.Size()
	rOnes, rBits := r.Mask.Size()
	return nBits == rBits && nOnes >= rOnes
}

func egressGrantEqual(a, b EgressGrant) bool {
	return strings.TrimSpace(a.CIDR) == strings.TrimSpace(b.CIDR) &&
		slices.Equal(a.Except, b.Except) && slices.Equal(a.Ports, b.Ports)
}

// OperatingModelWithEgress returns raw with its "egress" key replaced by
// e, or removed when e is empty. raw must be a JSON object (or empty).
func OperatingModelWithEgress(raw json.RawMessage, e SquadEgress) (json.RawMessage, error) {
	model := map[string]json.RawMessage{}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &model); err != nil {
			return nil, fmt.Errorf("operating_model: %w", err)
		}
		if model == nil {
			model = map[string]json.RawMessage{}
		}
	}
	e = CanonicalSquadEgress(e)
	if e.IsEmpty() {
		delete(model, "egress")
	} else {
		body, err := json.Marshal(e)
		if err != nil {
			return nil, err
		}
		model["egress"] = body
	}
	return json.Marshal(model)
}
