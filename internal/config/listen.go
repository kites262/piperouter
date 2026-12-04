package config

import (
	"fmt"
	"net/netip"
	"strconv"
	"strings"
)

// NormalizeListen canonicalizes a route listen specification:
//   - empty or whitespace-only → "" (preserved as empty so Validate rejects it;
//     no default is assumed by the config loader or API)
//   - "*" → "*"
//   - otherwise, trims whitespace and lowercases ASCII letters in the host
//     portion while leaving invalid forms intact for Validate to report.
func NormalizeListen(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || s == ListenAll {
		return s
	}
	return strings.ToLower(s)
}

// NormalizeRequestHost converts an inbound HTTP request's r.Host into its
// canonical listen key ("host" or "host:port", "[ipv6]" or "[ipv6]:port"):
//   - trims surrounding whitespace
//   - lowercases ASCII letters
//   - strips a single trailing dot from a domain host (RFC 3986 / DNS FQDN)
//
// When in is already clean lowercase ASCII without a trailing dot (the overwhelmingly
// common case on the request hot path), NormalizeRequestHost returns in with
// ZERO heap allocations.
func NormalizeRequestHost(in string) string {
	// Fast path: scan once for spaces, uppercase ASCII, or trailing dot before
	// any ":" / end of string.
	if len(in) == 0 {
		return ""
	}
	needsWork := false
	colonIdx := -1
	inBrackets := in[0] == '['
	closedBracket := false
	for i := 0; i < len(in); i++ {
		c := in[i]
		if c == ' ' || c == '\t' || (c >= 'A' && c <= 'Z') {
			needsWork = true
			break
		}
		if inBrackets {
			if c == ']' {
				closedBracket = true
			} else if closedBracket && c == ':' && colonIdx < 0 {
				colonIdx = i
			}
		} else if c == ':' {
			if colonIdx < 0 {
				colonIdx = i
			} else {
				// Multiple colons without brackets (unbracketed IPv6).
				colonIdx = -2
			}
		}
	}
	if !needsWork {
		hostEnd := len(in)
		if colonIdx >= 0 {
			hostEnd = colonIdx
		}
		if hostEnd > 0 && !inBrackets && in[hostEnd-1] == '.' {
			needsWork = true
		}
	}
	if !needsWork {
		return in
	}

	s := strings.TrimSpace(in)
	if s == "" {
		return ""
	}
	s = strings.ToLower(s)

	if strings.HasPrefix(s, "[") {
		return s
	}
	// Strip a single trailing dot on the host portion (e.g. "coodex.top.:8443" → "coodex.top:8443",
	// "coodex.top." → "coodex.top"). Do not touch unbracketed multi-colon strings.
	firstColon := strings.IndexByte(s, ':')
	if firstColon < 0 {
		return strings.TrimSuffix(s, ".")
	}
	if strings.IndexByte(s[firstColon+1:], ':') >= 0 {
		return s
	}
	host := strings.TrimSuffix(s[:firstColon], ".")
	return host + s[firstColon:]
}

// listenIssues validates a normalized route listen value.
// Valid values are "*" or "<host>[:<port>]" where:
//   - <host> is a valid DNS hostname (labels of [a-z0-9-], no leading/trailing '-',
//     no trailing '.', max 253 chars), an IPv4 literal, or a bracketed [IPv6] literal;
//   - optional :<port> is a decimal port in 1..65535 without leading '+'/'-' or leading zeros
//     (other than single digits);
//   - no scheme ("://"), path ("/"), query ("?"), fragment ("#"), userinfo ("@"),
//     whitespace, or wildcard ("*" inside host/port).
func listenIssues(listen string) []string {
	if listen == "" {
		return []string{"listen is required (use \"*\" to match all hosts or host[:port])"}
	}
	if listen == ListenAll {
		return nil
	}
	if strings.Contains(listen, "://") {
		return []string{`listen must be "*" or host[:port], without a URL scheme`}
	}
	if strings.ContainsAny(listen, "/?#@ \t\r\n") {
		return []string{`listen must not contain path, query, fragment, userinfo or whitespace`}
	}
	if strings.Contains(listen, "*") {
		return []string{`listen wildcards are not supported; use "*" to match all hosts or an exact host[:port]`}
	}

	var host, portStr string
	hasPort := false

	if strings.HasPrefix(listen, "[") {
		end := strings.IndexByte(listen, ']')
		if end < 0 {
			return []string{`listen has an unclosed "[" in IPv6 host`}
		}
		inner := listen[1:end]
		addr, err := netip.ParseAddr(inner)
		if err != nil || !addr.Is6() || addr.Zone() != "" {
			return []string{fmt.Sprintf("listen %q is not a valid bracketed IPv6 literal", listen[:end+1])}
		}
		rest := listen[end+1:]
		if rest != "" {
			if !strings.HasPrefix(rest, ":") {
				return []string{fmt.Sprintf("listen has unexpected %q after IPv6 literal", rest)}
			}
			hasPort = true
			portStr = rest[1:]
		}
	} else {
		firstColon := strings.IndexByte(listen, ':')
		if firstColon >= 0 {
			if strings.IndexByte(listen[firstColon+1:], ':') >= 0 {
				return []string{`IPv6 listen host must be enclosed in brackets, e.g. "[::1]" or "[::1]:8080"`}
			}
			host = listen[:firstColon]
			portStr = listen[firstColon+1:]
			hasPort = true
		} else {
			host = listen
		}
		if host == "" {
			return []string{`listen host must not be empty (use "*" to match all hosts)`}
		}
		if strings.HasSuffix(host, ".") {
			return []string{`listen host must not end with "."`}
		}
		if err := validateHostLiteralOrDomain(host); err != nil {
			return []string{err.Error()}
		}
	}

	if hasPort {
		if portStr == "" {
			return []string{`listen port must not be empty after ":"`}
		}
		if len(portStr) > 1 && portStr[0] == '0' {
			return []string{fmt.Sprintf("listen port %q must not have leading zeros", portStr)}
		}
		for i := 0; i < len(portStr); i++ {
			if portStr[i] < '0' || portStr[i] > '9' {
				return []string{fmt.Sprintf("listen port %q must be an integer between 1 and 65535", portStr)}
			}
		}
		p, err := strconv.Atoi(portStr)
		if err != nil || p < 1 || p > 65535 {
			return []string{fmt.Sprintf("listen port %q must be between 1 and 65535", portStr)}
		}
	}

	return nil
}

func validateHostLiteralOrDomain(host string) error {
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Is4() {
			return nil
		}
		return fmt.Errorf(`IPv6 listen host %q must be enclosed in brackets`, host)
	}
	if len(host) > 253 {
		return fmt.Errorf("listen host exceeds 253 characters")
	}
	labels := strings.Split(host, ".")
	allNumericLast := true
	last := labels[len(labels)-1]
	for i := 0; i < len(last); i++ {
		if last[i] < '0' || last[i] > '9' {
			allNumericLast = false
			break
		}
	}
	if len(labels) > 1 && allNumericLast {
		return fmt.Errorf("listen host %q is neither a valid IPv4 address nor a valid domain name", host)
	}
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 {
			return fmt.Errorf("listen host %q has an empty or oversized label", host)
		}
		if label[0] == '-' || label[len(label)-1] == '-' {
			return fmt.Errorf("listen host label %q must not start or end with '-'", label)
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
				return fmt.Errorf("listen host %q contains invalid character %q (use lowercase ASCII or punycode)", host, c)
			}
		}
	}
	return nil
}
