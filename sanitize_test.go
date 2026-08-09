package goal

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestStripSensitiveQuery(t *testing.T) {
	cases := []struct{ in, want string }{
		{"", ""},
		{"utm_source=newsletter", "utm_source=newsletter"},
		{"token=abc123&utm_source=x", "utm_source=x"},
		{"code=xyz&state=s1&ref=r", "ref=r"},
		{"a=1&b=2", "a=1&b=2"},
		{"key=leaked", ""},
		{"password=hunter2&user=me", "user=me"},
	}
	for _, c := range cases {
		if got := stripSensitiveQuery(c.in); got != c.want {
			t.Errorf("stripSensitiveQuery(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestCleanQueryHonorsConfig(t *testing.T) {
	old := Config.StripSensitiveQuery
	defer func() { Config.StripSensitiveQuery = old }()

	Config.StripSensitiveQuery = false
	if got := cleanQuery("token=abc"); got != "token=abc" {
		t.Errorf("StripSensitiveQuery=false: got %q, want untouched", got)
	}
	Config.StripSensitiveQuery = true
	if got := cleanQuery("token=abc"); got != "" {
		t.Errorf("StripSensitiveQuery=true: got %q, want empty", got)
	}
}

func TestCleanReferer(t *testing.T) {
	old := Config.StripSensitiveQuery
	defer func() { Config.StripSensitiveQuery = old }()
	Config.StripSensitiveQuery = true

	if got := cleanReferer("https://google.com/search?q=goal"); got != "https://google.com/search?q=goal" {
		t.Errorf("cleanReferer(no sensitive) = %q", got)
	}
	if got := cleanReferer("https://site.com/oauth?code=abc&state=xyz"); got != "https://site.com/oauth" {
		t.Errorf("cleanReferer(sensitive) = %q", got)
	}
	if got := cleanReferer("https://site.com/page?q=" + string(make([]byte, 3000))); len(got) > maxRefLen {
		t.Errorf("cleanReferer not truncated: len %d > %d", len(got), maxRefLen)
	}
}

func TestHashIP(t *testing.T) {
	day := time.Date(2026, 8, 8, 12, 0, 0, 0, time.UTC)

	h1 := hashIP("1.2.3.4", day)
	h2 := hashIP("1.2.3.4", day)
	if h1 != h2 || len(h1) != 16 {
		t.Fatalf("hashIP same day: %q vs %q (len %d)", h1, h2, len(h1))
	}
	if hashIP("1.2.3.4", day.Add(24*time.Hour)) == h1 {
		t.Error("hashIP should differ across days (daily salt)")
	}
	if hashIP("5.6.7.8", day) == h1 {
		t.Error("hashIP should differ across IPs")
	}
	if hashIP("", day) != "" {
		t.Error("hashIP of empty IP should be empty")
	}
}

func TestSummarizeMinCount(t *testing.T) {
	cases := []struct {
		total int64
		want  int
	}{
		{8, 3},       // small hobbyist site: breakdowns must appear
		{15, 3},      // same
		{299, 3},     // floor
		{300, 3},     // 300/100 = 3
		{5000, 50},   // 5000/100 = 50
		{100000, 50}, // ceiling
	}
	for _, c := range cases {
		if got := summarizeMinCount(c.total); got != c.want {
			t.Errorf("summarizeMinCount(%d) = %d, want %d", c.total, got, c.want)
		}
	}
}

func TestRequireToken(t *testing.T) {
	// Empty token: no auth.
	if h := requireToken("", okHandler()); h == nil {
		t.Fatal("requireToken with empty token returned nil handler")
	}

	// Wrong / missing credentials: 401.
	req := httptest.NewRequest("GET", "/", nil)
	rec := httptest.NewRecorder()
	requireToken("s3cret", okHandler()).ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Errorf("no creds: status = %d, want 401", rec.Code)
	}
	if rec.Header().Get("WWW-Authenticate") == "" {
		t.Error("no WWW-Authenticate header on 401")
	}

	// Correct password (any username): 200.
	req.SetBasicAuth("admin", "s3cret")
	rec = httptest.NewRecorder()
	requireToken("s3cret", okHandler()).ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Errorf("valid creds: status = %d, want 200", rec.Code)
	}
}

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
}
