package goal

import (
	"crypto/rand"
	"encoding/base64"
	"strings"
)

type Hit struct {
	ID               string
	Path             string
	Query            string
	Title            string
	VisitorID        string `db:"visitor_id"`
	IP               string
	Referer          string
	UserAgent        string `db:"user_agent"`
	Browser          string
	OS               string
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
	var buf [8]byte // 8 bytes → 11 base64 chars after stripping
	if _, err := rand.Read(buf[:]); err != nil {
		panic("crypto/rand failed: " + err.Error())
	}
	b64 := base64.StdEncoding.EncodeToString(buf[:])
	b64 = strings.NewReplacer("+", "", "/", "").Replace(b64)
	return b64[:size] // 11 chars available, slice to 10
}
