package goal

import (
	"crypto/rand"
	"encoding/base64"
)

type Hit struct {
	ID               string
	Path             string
	Query            string
	Title            string
	VisitorID        string `db:"visitor_id"`
	SessionID        string `db:"session_id"`
	IP               string
	Referer          string
	UserAgent        string `db:"user_agent"`
	Browser          string
	OS               string
	Country          string
	ResponseTime     int64 `db:"response_time"` // ms
	TimeOnPage       int64 `db:"time_on_page"`  // ms
	Width            int
	Height           int
	DevicePixelRatio int   `db:"device_pixel_ratio"`
	IsBot            bool  `db:"is_bot"`
	CreatedAt        int64 `db:"created_at"` // ms
}

func GenHitID() string {
	const size = 10
	// 8 random bytes → 11 base64 chars, sliced to 10 → ~58 bits of entropy.
	// Unpredictable (not timestamp-derived) so hit IDs can't be enumerated.
	// RawURLEncoding: no padding and no +/ characters, so the length is
	// always 11 — a fixed [:size] slice can never run short. (The previous
	// version stripped +/ from StdEncoding output, which shortened the
	// string by a variable amount and panicked on short random draws.)
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err != nil {
		panic("crypto/rand failed: " + err.Error())
	}
	b64 := base64.RawURLEncoding.EncodeToString(buf[:])
	return b64[:size]
}
