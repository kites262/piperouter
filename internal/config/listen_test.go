package config

import (
	"strings"
	"testing"
)

func TestNormalizeListen(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"*", "*"},
		{" * ", "*"},
		{"coodex.top", "coodex.top"},
		{"COODEX.TOP:8443", "coodex.top:8443"},
		{" [::1]:8080 ", "[::1]:8080"},
	}
	for _, tc := range tests {
		if got := NormalizeListen(tc.in); got != tc.want {
			t.Errorf("NormalizeListen(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestNormalizeRequestHost(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"coodex.top", "coodex.top"},
		{"coodex.top:8443", "coodex.top:8443"},
		{"COODEX.TOP:8443", "coodex.top:8443"},
		{"coodex.top.", "coodex.top"},
		{"coodex.top.:8443", "coodex.top:8443"},
		{"[::1]:8080", "[::1]:8080"},
		{"[2001:DB8::1]:443", "[2001:db8::1]:443"},
	}
	for _, tc := range tests {
		if got := NormalizeRequestHost(tc.in); got != tc.want {
			t.Errorf("NormalizeRequestHost(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestNormalizeRequestHostZeroAllocsFastPath(t *testing.T) {
	allocs := testing.AllocsPerRun(100, func() {
		_ = NormalizeRequestHost("coodex.top:8443")
		_ = NormalizeRequestHost("127.0.0.1:8080")
		_ = NormalizeRequestHost("[::1]:8080")
	})
	if allocs != 0 {
		t.Fatalf("NormalizeRequestHost allocated %.1f times on clean lowercase host, want 0", allocs)
	}
}

func TestValidateListenForms(t *testing.T) {
	valid := []string{
		"*",
		"coodex.top",
		"COODEX.TOP",
		"coodex.top:443",
		"sub.r8.ink:8080",
		"localhost",
		"localhost:3000",
		"127.0.0.1",
		"127.0.0.1:8080",
		"[::1]",
		"[::1]:8080",
		"[2001:db8::1]:443",
	}
	for _, lv := range valid {
		t.Run("valid_"+lv, func(t *testing.T) {
			c := baseConfig()
			c.Routes[0].Listen = lv
			c.Normalize()
			if err := Validate(c, ""); err != nil {
				t.Fatalf("Validate(listen=%q) = %v, want nil", lv, err)
			}
		})
	}

	invalid := []struct {
		listen string
		want   string
	}{
		{"", "listen is required"},
		{"   ", "listen is required"},
		{"https://coodex.top", "scheme"},
		{"coodex.top/v1", "path"},
		{"coodex.top?x=1", "query"},
		{"user@coodex.top", "userinfo"},
		{"*.coodex.top", "wildcards"},
		{"coodex.top:*", "wildcards"},
		{":8080", "empty"},
		{"coodex.top:", "port"},
		{"coodex.top:0", "between 1 and 65535"},
		{"coodex.top:65536", "between 1 and 65535"},
		{"coodex.top:080", "leading zeros"},
		{"coodex.top:abc", "integer"},
		{"coodex.top.", `end with "."`},
		{"-bad.example.com", "start or end"},
		{"bad-.example.com", "start or end"},
		{"bad..example.com", "empty"},
		{"999.1.1.1", "neither a valid IPv4"},
		{"::1", "brackets"},
		{"[::1", "unclosed"},
		{"[not-ipv6]:80", "IPv6"},
	}
	for _, tc := range invalid {
		t.Run("invalid_"+tc.listen, func(t *testing.T) {
			c := baseConfig()
			c.Routes[0].Listen = tc.listen
			c.Normalize()
			err := Validate(c, "")
			if err == nil {
				t.Fatalf("Validate(listen=%q) succeeded, want error containing %q", tc.listen, tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Validate(listen=%q) = %q, want substring %q", tc.listen, err.Error(), tc.want)
			}
		})
	}
}

func TestValidateListenPrefixUniqueness(t *testing.T) {
	// Same prefix on different listen hosts is valid.
	c := baseConfig()
	c.Routes = []RouteConfig{
		{Name: "wild", Listen: "*", Prefix: "/v1", Proxy: &ProxyOptions{Target: "https://a.example.com"}},
		{Name: "coodex", Listen: "coodex.top", Prefix: "/v1", Proxy: &ProxyOptions{Target: "https://b.example.com"}},
		{Name: "coodex-port", Listen: "coodex.top:8443", Prefix: "/v1", Proxy: &ProxyOptions{Target: "https://c.example.com"}},
		{Name: "r8", Listen: "r8.ink", Prefix: "/v1", Proxy: &ProxyOptions{Target: "https://d.example.com"}},
	}
	c.Normalize()
	if err := Validate(c, ""); err != nil {
		t.Fatalf("same prefix across distinct listens rejected: %v", err)
	}

	// Same (listen, prefix) with DIFFERENT match modes ("exact" above "prefix") is valid.
	diffMatch := c.Clone()
	diffMatch.Routes = append([]RouteConfig{{
		Name:   "coodex-exact",
		Listen: "coodex.top",
		Prefix: "/v1",
		Match:  MatchExact,
		Proxy:  &ProxyOptions{Target: "https://exact.example.com"},
	}}, diffMatch.Routes...)
	diffMatch.Normalize()
	if err := Validate(diffMatch, ""); err != nil {
		t.Fatalf("same listen+prefix with distinct match modes rejected: %v", err)
	}

	// Duplicate (listen, prefix, match) after case normalization is rejected.
	dup := c.Clone()
	dup.Routes = append(dup.Routes, RouteConfig{
		Name:   "coodex-dup",
		Listen: "COODEX.TOP",
		Prefix: "/v1",
		Proxy:  &ProxyOptions{Target: "https://e.example.com"},
	})
	dup.Normalize()
	err := Validate(dup, "")
	if err == nil || !strings.Contains(err.Error(), "duplicate listen") {
		t.Fatalf("expected duplicate listen+prefix rejection, got: %v", err)
	}
}
