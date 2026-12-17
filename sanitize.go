package goal

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Field length caps for untrusted input (beacon payload, referer). Prevents a
// hostile client from storing unbounded junk and bloating the database.
const (
	maxPathLen  = 2048
	maxTitleLen = 512
	maxRefLen   = 2048
	maxQueryLen = 2048
	maxIDLen    = 64
)

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// sensitiveQueryParams are stripped from stored query strings and referers:
// they commonly carry credentials (OAuth codes, tokens, session ids) that
// would otherwise live in the database forever.
var sensitiveQueryParams = []string{
	"token", "access_token", "code", "key", "api_key", "apikey",
	"auth", "session", "password", "passwd", "secret", "jwt",
	"signature", "private_key", "state", "sig",
}

// stripSensitiveQuery removes sensitive parameters from a raw query string.
// Returns the input unchanged if nothing was stripped.
func stripSensitiveQuery(raw string) string {
	if raw == "" {
		return ""
	}
	v, err := url.ParseQuery(raw)
	if err != nil {
		return raw
	}
	changed := false
	for _, k := range sensitiveQueryParams {
		if _, ok := v[k]; ok {
			delete(v, k)
			changed = true
		}
	}
	if !changed {
		return raw
	}
	return v.Encode()
}

// hashIP returns a daily-salted SHA-256 of the IP. The same IP maps to
// different hashes on different days, so individual visitors can't be tracked
// across days, while counts within a day stay correct. Truncated to 16 hex
// chars — plenty for counting, useless for reversal without the day salt.
func hashIP(ip string, day time.Time) string {
	if ip == "" {
		return ""
	}
	h := sha256.New()
	h.Write([]byte(day.Format("2006-01-02")))
	h.Write([]byte{0})
	h.Write([]byte(ip))
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// cleanQuery truncates and optionally strips sensitive params from a raw
// query string before storage.
func cleanQuery(raw string, strip bool) string {
	raw = truncate(raw, maxQueryLen)
	if strip {
		return stripSensitiveQuery(raw)
	}
	return raw
}

// cleanReferer truncates a Referer header and strips sensitive params from
// its query portion.
func cleanReferer(raw string, strip bool) string {
	raw = truncate(raw, maxRefLen)
	if strip {
		if i := strings.IndexByte(raw, '?'); i >= 0 {
			q := stripSensitiveQuery(raw[i+1:])
			if q == "" {
				return raw[:i]
			}
			return raw[:i+1] + q
		}
	}
	return raw
}

// clientIP returns the request's IP honoring the instance's TrustProxy
// setting. Used for geo lookup and bot-range checks, which need the real
// address even when the stored value is hashed.
func (i *Instance) clientIP(r *http.Request) string {
	return parseIP(r, i.trustProxy)
}

// ipFor returns the request IP, optionally hashed. Shared by the middleware
// and beacon paths so both apply the same policy.
func ipFor(r *http.Request, hashIPs, trustProxy bool) string {
	ip := parseIP(r, trustProxy)
	if hashIPs && ip != "" {
		return hashIP(ip, time.Now())
	}
	return ip
}

// cleanQuery applies the instance's StripSensitiveQuery setting.
func (i *Instance) cleanQuery(raw string) string {
	return cleanQuery(raw, i.Config.StripSensitiveQuery)
}

// cleanReferer applies the instance's StripSensitiveQuery setting.
func (i *Instance) cleanReferer(raw string) string {
	return cleanReferer(raw, i.Config.StripSensitiveQuery)
}

// ipFor applies the instance's TrustProxy and HashIPs settings.
func (i *Instance) ipFor(r *http.Request) string {
	return ipFor(r, i.Config.HashIPs, i.trustProxy)
}

// summarizeMinCount scales the named-count threshold with the day's traffic:
// a fixed floor of 10 hides every breakdown on small hobbyist sites (8
// hits/day → nothing), while a percentage keeps long-tail noise out of busy
// sites. 3 is the floor, 50 the ceiling.
func summarizeMinCount(dayTotal int64) int {
	if dayTotal < 300 {
		return 3
	}
	n := dayTotal / 100
	if n > 50 {
		return 50
	}
	return int(n)
}
