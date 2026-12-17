package goal

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"zgo.at/isbot"
)

// botResult must judge the resolved client IP, not r.RemoteAddr: behind a
// reverse proxy RemoteAddr is the proxy's address (so a cloud-hosted proxy
// would mark every visitor a bot, and a real visitor's cloud IP would never be
// checked at all). It must also accept a bare IP — isbot.Bot hands RemoteAddr
// straight to net.ParseIP, which rejects the "ip:port" form and silently
// skipped the range check.
func TestBotResultUsesResolvedClientIP(t *testing.T) {
	// 54.208.0.1 is in an AWS range, so isbot.IPRange flags it.
	const cloudIP = "54.208.0.1"
	if isbot.IPRange(cloudIP) == isbot.NoBotKnown {
		t.Skipf("isbot no longer flags %s as a cloud range", cloudIP)
	}

	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh) Chrome/120.0.0.0")
	// The proxy's own address is a normal one, and RemoteAddr is "ip:port".
	req.RemoteAddr = "10.0.0.5:443"

	if got := botResult(req, cloudIP); isbot.Is(got) != isbot.Is(isbot.IPRange(cloudIP)) {
		t.Errorf("botResult(clientIP=%s) = %v, want the cloud range verdict", cloudIP, got)
	}
	if got := botResult(req, "10.0.0.5"); isbot.Is(got) {
		t.Errorf("botResult(clientIP=10.0.0.5) = %v, want not a bot (private IP)", got)
	}
}

func TestBotResultPrefetchAndUserAgent(t *testing.T) {
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-Purpose", "prefetch")
	if got := botResult(req, "10.0.0.5"); got != isbot.BotPrefetch {
		t.Errorf("prefetch request = %v, want BotPrefetch", got)
	}

	req = httptest.NewRequest("GET", "/", nil)
	req.Header.Set("User-Agent", "Googlebot/2.1 (+http://www.google.com/bot.html)")
	if got := botResult(req, "10.0.0.5"); !isbot.Is(got) {
		t.Errorf("Googlebot UA = %v, want a bot verdict", got)
	}

	req = httptest.NewRequest("GET", "/", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) Chrome/120.0.0.0")
	if got := botResult(req, "8.8.8.8"); isbot.Is(got) {
		t.Errorf("ordinary browser = %v, want not a bot", got)
	}
}

// A client-supplied is_bot signal is ORed with the server verdict: the server
// never trusts the beacon to say "not a bot".
func TestBeaconIsBotSignalOnlyAdds(t *testing.T) {
	store := testStore(t)
	mux := NewCollectorMux(CollectorConfig{Store: store, Sites: newSiteRegistry()})

	post := func(isBot bool) {
		body := `{"path":"/","is_bot":` + map[bool]string{true: "true", false: "false"}[isBot] + `}`
		req := httptest.NewRequest("POST", "/api/hit", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh) Chrome/120.0.0.0")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("beacon status = %d, want 204", rec.Code)
		}
	}
	post(true)  // flagged by the client
	post(false) // plain browser

	stats, err := store.QueryStats(time.Now().Add(-time.Hour), time.Now().Add(time.Hour), QueryOptions{})
	if err != nil {
		t.Fatalf("QueryStats: %v", err)
	}
	if stats.BotHits != 1 {
		t.Errorf("BotHits = %d, want 1 (the client-flagged hit)", stats.BotHits)
	}
}
