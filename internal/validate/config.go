// config.go — checks for values that end up in config files or shell commands.
package validate

import (
	"fmt"
	"net"
	"reflect"
	"regexp"
	"strings"
	"unicode"
)

var (
	rePorts     = regexp.MustCompile(`^\d{1,5}([-:]\d{1,5})?( *, *\d{1,5}([-:]\d{1,5})?)*$`)
	reHost      = regexp.MustCompile(`^[a-zA-Z0-9_]([a-zA-Z0-9_.\-]*[a-zA-Z0-9_])?\.?$`)
	reKeepalive = regexp.MustCompile(`^(off|\d+( *- *\d+)?)?$`)
)

// OneLine drops control characters, so that a value cannot start a new line in
// a config file (wg-quick runs a PostUp line wherever it finds one).
func OneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return -1
		}
		return r
	}, s)
}

// SingleLine rejects a value that OneLine would change.
func SingleLine(field, s string) error {
	if OneLine(s) != s {
		return fmt.Errorf("%s must not contain line breaks or control characters", field)
	}
	return nil
}

// OneLineStrings applies OneLine to every string field of the struct at p.
func OneLineStrings(p any) {
	v := reflect.ValueOf(p).Elem()
	for i := 0; i < v.NumField(); i++ {
		if f := v.Field(i); f.Kind() == reflect.String && f.CanSet() {
			f.SetString(OneLine(f.String()))
		}
	}
}

// SingleLineStrings is SingleLine for every string field of the struct at p.
func SingleLineStrings(p any) error {
	v := reflect.ValueOf(p).Elem()
	for i := 0; i < v.NumField(); i++ {
		if f := v.Field(i); f.Kind() == reflect.String {
			if err := SingleLine(v.Type().Field(i).Name, f.String()); err != nil {
				return err
			}
		}
	}
	return nil
}

// Ports validates "443", "80,443" or "8000-8100" as used in firewall rules.
func Ports(s string) error {
	if s = strings.TrimSpace(s); s != "" && !rePorts.MatchString(s) {
		return fmt.Errorf("invalid port list %q", s)
	}
	return nil
}

// Address validates an alias entry: IP, CIDR or host name, as iptables takes it.
func Address(s string) error {
	if net.ParseIP(s) != nil {
		return nil
	}
	if _, _, err := net.ParseCIDR(s); err == nil {
		return nil
	}
	if len(s) <= 253 && reHost.MatchString(s) {
		return nil
	}
	return fmt.Errorf("invalid address %q: want an IP, a CIDR or a host name", s)
}

// AllowedIPs validates a comma-separated list of addresses or prefixes.
func AllowedIPs(s string) error {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	for _, p := range strings.Split(s, ",") {
		p = strings.Trim(p, " ")
		if _, _, err := net.ParseCIDR(p); err != nil && net.ParseIP(p) == nil {
			return fmt.Errorf("invalid allowed IP %q", p)
		}
	}
	return nil
}

// PeerEndpoint validates "host:port" of a peer.
func PeerEndpoint(s string) error {
	if s == "" {
		return nil
	}
	i := strings.LastIndex(s, ":")
	if i < 1 {
		return fmt.Errorf("endpoint must be in host:port format")
	}
	host := strings.TrimSuffix(strings.TrimPrefix(s[:i], "["), "]")
	if Ports(s[i+1:]) != nil || s[i+1:] == "" || (net.ParseIP(host) == nil && !reHost.MatchString(host)) {
		return fmt.Errorf("invalid endpoint %q", s)
	}
	return nil
}

// Keepalive validates the AWG 3.1+ keepalive override: seconds, a range or "off".
func Keepalive(s string) error {
	if !reKeepalive.MatchString(s) {
		return fmt.Errorf("invalid persistent keepalive %q", s)
	}
	return nil
}
