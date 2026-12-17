package goal

import (
	"net"
	"net/http"
	"strings"

	"zgo.at/isbot"
)

var trueClientIP = http.CanonicalHeaderKey("True-Client-IP")
var xForwardedFor = http.CanonicalHeaderKey("X-Forwarded-For")
var xRealIP = http.CanonicalHeaderKey("X-Real-IP")

// parseIP returns the client IP. Proxy-forwarded headers (X-Forwarded-For /
// X-Real-IP / True-Client-IP) are only believed when trustProxy is true —
// that must only be enabled when the server sits behind a reverse proxy the
// operator controls. Otherwise any client can spoof X-Forwarded-For to
// bypass the rate limiter and pollute IP stats.
func parseIP(r *http.Request, trustProxy bool) string {
	addr := r.RemoteAddr
	i := strings.LastIndex(addr, ":")
	if i == -1 {
		i = len(addr)
	}
	ip := addr[:i]
	ip = strings.NewReplacer("[", "", "]", "").Replace(ip)
	if trustProxy {
		if tcip := r.Header.Get(trueClientIP); tcip != "" {
			ip = tcip
		} else if xrip := r.Header.Get(xRealIP); xrip != "" {
			ip = xrip
		} else if xff := r.Header.Get(xForwardedFor); xff != "" {
			i := strings.Index(xff, ",")
			if i == -1 {
				i = len(xff)
			}
			ip = xff[:i]
		}
	}
	if ip == "" || net.ParseIP(ip) == nil {
		return ""
	}
	return ip
}

// parseIP applies the instance's TrustProxy setting.
func (i *Instance) parseIP(r *http.Request) string {
	return parseIP(r, i.trustProxy)
}

// botResult reports why a request looks like a bot, or isbot.NoBotKnown.
//
// It takes the resolved client IP rather than using isbot.Bot: isbot.Bot
// reads r.RemoteAddr, which behind a reverse proxy is the proxy's address.
// That makes the cloud-IP-range check useless (and, if the proxy itself sits
// in a cloud range, marks every visitor a bot). It also hands the raw
// RemoteAddr to net.ParseIP, which rejects "ip:port", so the range check never
// fired at all.
func botResult(r *http.Request, clientIP string) isbot.Result {
	if isbot.Prefetch(r.Header) {
		return isbot.BotPrefetch
	}
	if res := isbot.UserAgent(r.UserAgent()); res != isbot.NoBotKnown && res != isbot.NoBotNoMatch {
		return res
	}
	return isbot.IPRange(clientIP)
}

func parseBrowser(r *http.Request) string {
	ua := r.UserAgent()
	// Order matters: check specific Chromium forks before generic Chrome,
	// and Edge before Safari, since both include "Chrome" and "Safari" in their UAs.
	switch {
	case strings.Contains(ua, "Edg"):
		return "Edge"
	case strings.Contains(ua, "OPR"), strings.Contains(ua, "OPT"):
		return "Opera"
	case strings.Contains(ua, "Vivaldi"):
		return "Vivaldi"
	case strings.Contains(ua, "YaBrowser"):
		return "Yandex"
	case strings.Contains(ua, "Firefox"), strings.Contains(ua, "FxiOS"):
		return "Firefox"
	case strings.Contains(ua, "Trident"):
		return "Internet Explorer"
	case strings.Contains(ua, "Chrome"):
		return "Chrome"
	case strings.Contains(ua, "Safari"):
		return "Safari"
	}
	return ""
}

func parseOS(r *http.Request) string {
	ua := r.UserAgent()
	if strings.Contains(ua, "iPhone") || strings.Contains(ua, "Apple-iPhone") {
		return "iPhone"
	} else if strings.Contains(ua, "Windows Phone") {
		return "Windows Phone"
	} else if strings.Contains(ua, "Android") {
		return "Android"
	} else if strings.Contains(ua, "Windows NT") {
		return "Windows"
	} else if strings.Contains(ua, "CrOS") {
		return "ChromeOS"
	} else if strings.Contains(ua, "Macintosh") {
		return "Mac"
	} else if strings.Contains(ua, "Linux") {
		return "Linux"
	}
	return ""
}
