package goal

import (
	"net/http/httptest"
	"testing"
)

func TestParseBrowser(t *testing.T) {
	cases := []struct {
		ua   string
		want string
	}{
		{"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36", "Chrome"},
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36 Edg/120.0.0.0", "Edge"},
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:121.0) Gecko/20100101 Firefox/121.0", "Firefox"},
		{"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.2 Safari/605.1.15", "Safari"},
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36 OPR/106.0.0.0", "Opera"},
		{"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36 Vivaldi/6.5", "Vivaldi"},
		{"Mozilla/5.0 (Windows NT 6.3; WOW64; Trident/7.0; rv:11.0) like Gecko", "Internet Explorer"},
		{"", ""},
		{"curl/8.4.0", ""},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("User-Agent", c.ua)
		got := parseBrowser(r)
		if got != c.want {
			t.Errorf("parseBrowser(%q) = %q, want %q", c.ua, got, c.want)
		}
	}
}

// parseBrowser should prefer Edge over Chrome (Edge UA contains "Chrome").
func TestParseBrowserEdgeBeforeChrome(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36 Edg/120.0.0.0")
	if got := parseBrowser(r); got != "Edge" {
		t.Errorf("Edge UA: got %q, want Edge", got)
	}
}

func TestParseOS(t *testing.T) {
	cases := []struct {
		ua   string
		want string
	}{
		{"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36", "Windows"},
		{"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15", "Mac"},
		{"Mozilla/5.0 (iPhone; CPU iPhone OS 17_2 like Mac OS X) AppleWebKit/605.1.15", "iPhone"},
		{"Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36", "Android"},
		{"Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36", "Linux"},
		{"Mozilla/5.0 (Windows Phone 10.0; Android 6.0.1) AppleWebKit/537.36", "Windows Phone"},
		{"Mozilla/5.0 (X11; CrOS x86_64 14541.0.0) AppleWebKit/537.36", "ChromeOS"},
		{"", ""},
		{"curl/8.4.0", ""},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("User-Agent", c.ua)
		got := parseOS(r)
		if got != c.want {
			t.Errorf("parseOS(%q) = %q, want %q", c.ua, got, c.want)
		}
	}
}

func TestParseIP(t *testing.T) {
	// Proxy-forwarded headers are only believed when trustProxy is set.
	defer func() { trustProxy = false }()

	cases := []struct {
		name       string
		remoteAddr string
		headers    map[string]string
		trustProxy bool
		want       string
	}{
		{"direct", "192.168.1.1:12345", map[string]string{}, false, "192.168.1.1"},
		{"x-forwarded-for", "10.0.0.1:80", map[string]string{"X-Forwarded-For": "203.0.113.5, 70.0.0.1"}, true, "203.0.113.5"},
		{"x-real-ip", "10.0.0.1:80", map[string]string{"X-Real-IP": "198.51.100.7"}, true, "198.51.100.7"},
		{"true-client-ip", "10.0.0.1:80", map[string]string{"True-Client-IP": "198.51.100.9"}, true, "198.51.100.9"},
		{"true-client-ip-priority", "10.0.0.1:80", map[string]string{"True-Client-IP": "1.1.1.1", "X-Real-IP": "2.2.2.2"}, true, "1.1.1.1"},
		// Without trustProxy, spoofed headers are ignored — the rate limiter
		// and IP stats key on the real socket address.
		{"header-ignored-without-trust", "10.0.0.1:80", map[string]string{"X-Forwarded-For": "203.0.113.5"}, false, "10.0.0.1"},
		{"ipv6", "[2001:db8::1]:12345", map[string]string{}, false, "2001:db8::1"},
		{"invalid", "not-an-ip:12345", map[string]string{}, false, ""},
		{"empty", "", map[string]string{}, false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			trustProxy = c.trustProxy
			r := httptest.NewRequest("GET", "/", nil)
			r.RemoteAddr = c.remoteAddr
			for k, v := range c.headers {
				r.Header.Set(k, v)
			}
			got := parseIP(r)
			if got != c.want {
				t.Errorf("parseIP() = %q, want %q", got, c.want)
			}
		})
	}
}
