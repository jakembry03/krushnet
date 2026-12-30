package policy

import (
	"fmt"
	"strings"

	"github.com/miekg/dns"
)

// NormalizePattern turns user input like "https://www.YouTube.com/watch", "*.example.com."
// or "example.com" into a bare lowercase domain. A rule for "example.com" covers the
// domain itself and every subdomain.
func NormalizePattern(p string) (string, error) {
	s := strings.TrimSpace(strings.ToLower(p))
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	if i := strings.LastIndex(s, "@"); i >= 0 {
		s = s[i+1:]
	}
	if h, _, ok := strings.Cut(s, ":"); ok {
		s = h
	}
	s = strings.TrimPrefix(s, "*.")
	s = strings.TrimPrefix(s, ".")
	s = strings.TrimSuffix(s, ".")
	if s == "" {
		return "", fmt.Errorf("empty domain")
	}
	if strings.ContainsAny(s, "* ") {
		return "", fmt.Errorf("%q: wildcards are only allowed as a leading *.", p)
	}
	if _, ok := dns.IsDomainName(s); !ok {
		return "", fmt.Errorf("%q is not a valid domain name", p)
	}
	for _, label := range strings.Split(s, ".") {
		if label == "" {
			return "", fmt.Errorf("%q has an empty label", p)
		}
	}
	return s, nil
}

// NormalizeQName lowercases a query name and strips the trailing root dot.
func NormalizeQName(q string) string {
	return strings.TrimSuffix(strings.ToLower(q), ".")
}

// suffixes calls fn for qname and each parent domain, most specific first.
// It stops early if fn returns false.
func suffixes(qname string, fn func(string) bool) {
	for {
		if !fn(qname) {
			return
		}
		i := strings.IndexByte(qname, '.')
		if i < 0 {
			return
		}
		qname = qname[i+1:]
	}
}
