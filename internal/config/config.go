// Package config loads krushnet's YAML configuration with environment overrides.
package config

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"time"

	"gopkg.in/yaml.v3"
)

type Upstream struct {
	Name string `yaml:"name"`
	// Type is "doh", "dot" or "udp".
	Type string `yaml:"type"`
	// Address: for doh a URL (https://1.1.1.1/dns-query); for dot/udp host:port.
	Address string `yaml:"address"`
	// ServerName is the TLS name to verify for DoT (and DoH when BootstrapIP is set).
	ServerName string `yaml:"server_name"`
	// BootstrapIP, for DoH URLs with a hostname, dials this IP instead of resolving the host.
	BootstrapIP string `yaml:"bootstrap_ip"`
	// AllowTLS12 permits TLS 1.2 for resolvers that cannot do TLS 1.3. Default is 1.3 only.
	AllowTLS12 bool `yaml:"allow_tls12"`
}

type DNS struct {
	Listen    string     `yaml:"listen"`
	Upstreams []Upstream `yaml:"upstreams"`
	CacheSize int        `yaml:"cache_size"`
	BlockTTL  uint32     `yaml:"block_ttl"`
	Timeout   Duration   `yaml:"timeout"`
	// LANResolver is asked for device hostnames (reverse lookups). Empty means
	// the default gateway (the router); "off" turns hostname lookups off.
	LANResolver string `yaml:"lan_resolver"`
	// LocalDomains are extra domains answered by the LAN resolver, on top of the
	// built-in ones (lan, home.arpa, localdomain, internal, private reverse zones).
	LocalDomains []string `yaml:"local_domains"`
}

type DHCP struct {
	Enabled    bool     `yaml:"enabled"`
	Interface  string   `yaml:"interface"`
	ServerIP   string   `yaml:"server_ip"`
	RangeStart string   `yaml:"range_start"`
	RangeEnd   string   `yaml:"range_end"`
	Netmask    string   `yaml:"netmask"`
	Gateway    string   `yaml:"gateway"`
	DNS        []string `yaml:"dns"`
	LeaseTime  Duration `yaml:"lease_time"`
	Domain     string   `yaml:"domain"`
}

type HTTP struct {
	Listen       []string `yaml:"listen"`
	SecureCookie bool     `yaml:"secure_cookie"`
}

type Config struct {
	DataDir  string `yaml:"data_dir"`
	Timezone string `yaml:"timezone"`
	DNS      DNS    `yaml:"dns"`
	DHCP     DHCP   `yaml:"dhcp"`
	HTTP     HTTP   `yaml:"http"`
}

// Duration is a time.Duration that unmarshals from strings like "12h".
type Duration struct{ time.Duration }

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	v, err := time.ParseDuration(n.Value)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", n.Value, err)
	}
	d.Duration = v
	return nil
}

func Default() Config {
	return Config{
		DataDir:  "./data",
		Timezone: "Local",
		DNS: DNS{
			Listen:    ":53",
			CacheSize: 10000,
			BlockTTL:  10,
			Timeout:   Duration{3 * time.Second},
			Upstreams: []Upstream{
				{Name: "cloudflare", Type: "doh", Address: "https://1.1.1.1/dns-query"},
				{Name: "quad9", Type: "doh", Address: "https://9.9.9.9/dns-query"},
			},
		},
		DHCP: DHCP{
			Enabled:   false,
			Netmask:   "255.255.255.0",
			LeaseTime: Duration{12 * time.Hour},
			Domain:    "lan",
		},
		HTTP: HTTP{Listen: []string{":8080"}},
	}
}

// Load reads path (if it exists) over the defaults and applies env overrides.
func Load(path string) (Config, error) {
	cfg := Default()
	if path != "" {
		b, err := os.ReadFile(path)
		switch {
		case err == nil:
			if err := yaml.Unmarshal(b, &cfg); err != nil {
				return cfg, fmt.Errorf("parse %s: %w", path, err)
			}
		case !os.IsNotExist(err):
			return cfg, err
		}
	}
	if v := os.Getenv("KRUSHNET_DATA_DIR"); v != "" {
		cfg.DataDir = v
	}
	if v := os.Getenv("KRUSHNET_DNS_LISTEN"); v != "" {
		cfg.DNS.Listen = v
	}
	if v := os.Getenv("KRUSHNET_HTTP_LISTEN"); v != "" {
		cfg.HTTP.Listen = []string{v}
	}
	if v := os.Getenv("KRUSHNET_TZ"); v != "" {
		cfg.Timezone = v
	}
	return cfg, cfg.Validate()
}

func (c Config) Location() (*time.Location, error) {
	if c.Timezone == "" || c.Timezone == "Local" {
		return time.Local, nil
	}
	return time.LoadLocation(c.Timezone)
}

func (c Config) Validate() error {
	if v := c.DNS.LANResolver; v != "" && v != "off" {
		host := v
		if h, _, err := net.SplitHostPort(v); err == nil {
			host = h
		}
		if net.ParseIP(host) == nil {
			return fmt.Errorf("dns.lan_resolver: %q is not an IP address (or \"off\")", v)
		}
	}
	if len(c.DNS.Upstreams) == 0 {
		return fmt.Errorf("dns.upstreams: at least one upstream is required")
	}
	for i, u := range c.DNS.Upstreams {
		switch u.Type {
		case "doh", "dot", "udp":
		default:
			return fmt.Errorf("dns.upstreams[%d]: type must be doh, dot or udp", i)
		}
		if u.Address == "" {
			return fmt.Errorf("dns.upstreams[%d]: address is required", i)
		}
	}
	if _, err := c.Location(); err != nil {
		return fmt.Errorf("timezone: %w", err)
	}
	if c.DHCP.Enabled {
		for name, v := range map[string]string{
			"server_ip": c.DHCP.ServerIP, "range_start": c.DHCP.RangeStart,
			"range_end": c.DHCP.RangeEnd, "netmask": c.DHCP.Netmask, "gateway": c.DHCP.Gateway,
		} {
			if _, err := netip.ParseAddr(v); err != nil {
				return fmt.Errorf("dhcp.%s: %q is not an IPv4 address", name, v)
			}
		}
		if c.DHCP.Interface == "" {
			return fmt.Errorf("dhcp.interface is required when dhcp is enabled")
		}
		s, _ := netip.ParseAddr(c.DHCP.RangeStart)
		e, _ := netip.ParseAddr(c.DHCP.RangeEnd)
		if e.Less(s) {
			return fmt.Errorf("dhcp.range_end is before range_start")
		}
	}
	return nil
}
