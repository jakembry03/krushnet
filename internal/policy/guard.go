package policy

// BypassGuard lists domains blocked for everyone (unless a device, group or global
// allow rule overrides them) so devices fall back to krushnet for DNS.
//
// Blocked guard names get NXDOMAIN rather than 0.0.0.0, because the Firefox canary
// (use-application-dns.net) and iCloud Private Relay check for "no address".
var BypassGuard = []string{
	// Browser / OS signals
	"use-application-dns.net", // Firefox: disables automatic DoH
	"mask.icloud.com",         // iCloud Private Relay
	"mask-h2.icloud.com",

	// Public DNS-over-HTTPS / DNS-over-TLS endpoints
	"dns.google",
	"dns.google.com",
	"dns64.dns.google",
	"cloudflare-dns.com", // includes mozilla., chrome., family., security. subdomains
	"one.one.one.one",
	"dns.quad9.net",
	"dns9.quad9.net",
	"dns10.quad9.net",
	"dns11.quad9.net",
	"dns12.quad9.net",
	"doh.opendns.com",
	"doh.familyshield.opendns.com",
	"dns.adguard.com",
	"dns-family.adguard.com",
	"dns-unfiltered.adguard.com",
	"adguard-dns.com",
	"adguard-dns.io",
	"dns.nextdns.io",
	"doh.cleanbrowsing.org",
	"doh.mullvad.net",
	"dns.mullvad.net",
	"dns.controld.com",
	"freedns.controld.com",
	"doh.dns.sb",
	"dot.sb",
	"doh.libredns.gr",
	"dot.libredns.gr",
	"ordns.he.net",
	"doh.xfinity.com",
	"dns.alidns.com",
	"doh.pub",
	"dot.pub",
	"dns.switch.ch",
	"dns.digitale-gesellschaft.ch",
	"doh.ffmuc.net",
	"dns.decloudus.com",
	"dns.dnshome.de",
	"doh.applied-privacy.net",
	"dns.njal.la",
	"dns.rubyfish.cn",
	"dns.twnic.tw",
	"doh.360.cn",
	"dns.alekberg.net",
	"dns0.eu",
}
