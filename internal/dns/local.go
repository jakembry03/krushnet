package dns

import "strings"

// LocalZones are the names that belong to the home network rather than the
// internet: the router's local domain (e.g. alfred.lan), single-label names, and
// reverse lookups of private addresses. krushnet sends these to the LAN
// resolver (the router) instead of the encrypted upstreams, which cannot answer
// them and should not see them.
type LocalZones struct {
	zones map[string]bool
}

// defaultLocalZones are always local. The reverse zones cover 10/8, 172.16/12,
// 192.168/16, 169.254/16 (link-local), fc00::/7 (ULA) and fe80::/10.
var defaultLocalZones = []string{
	"lan", "home.arpa", "localdomain", "internal",
	"10.in-addr.arpa", "168.192.in-addr.arpa", "254.169.in-addr.arpa",
	"c.f.ip6.arpa", "d.f.ip6.arpa",
	"8.e.f.ip6.arpa", "9.e.f.ip6.arpa", "a.e.f.ip6.arpa", "b.e.f.ip6.arpa",
}

// NewLocalZones returns the default local zones plus extra domains.
func NewLocalZones(extra ...string) *LocalZones {
	z := &LocalZones{zones: map[string]bool{}}
	for _, d := range defaultLocalZones {
		z.zones[d] = true
	}
	for i := 16; i <= 31; i++ {
		z.zones[itoa(i)+".172.in-addr.arpa"] = true
	}
	for _, d := range extra {
		d = strings.Trim(strings.ToLower(strings.TrimSpace(d)), ".")
		if d != "" {
			z.zones[d] = true
		}
	}
	return z
}

// Match reports whether qname (normalized: lowercase, no trailing dot) is local.
func (z *LocalZones) Match(qname string) bool {
	if z == nil || qname == "" {
		return false
	}
	if !strings.Contains(qname, ".") {
		return true // "alfred", "printer": single-label names are never public
	}
	for name := qname; ; {
		if z.zones[name] {
			return true
		}
		i := strings.IndexByte(name, '.')
		if i < 0 {
			return false
		}
		name = name[i+1:]
	}
}
