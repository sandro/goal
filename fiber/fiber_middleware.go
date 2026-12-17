// Package fiber provides a Fiber middleware that records hits with goal,
// mirroring GoalMiddleware for net/http apps. Import it as
// "github.com/sandro/goal/fiber" (a nested module, so the root goal module
// has no dependency on gofiber).
package fiber

import (
	"net/http"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/sandro/goal"
	"github.com/valyala/fasthttp/fasthttpadaptor"
)

// FiberConfig configures the middleware. Instance is the collector the hits
// are recorded to; nil means the package-level default instance.
type FiberConfig struct {
	Next      func(c *fiber.Ctx) bool
	VisitorID func(c *fiber.Ctx) string
	// Secure sets the Secure flag on cookies. Set when serving behind HTTPS.
	Secure bool
	// Instance is the collector the hits are recorded to. Nil means the
	// package-level default instance (goal.DefaultInstance).
	Instance *goal.Instance
}

var FiberConfigDefault = FiberConfig{
	Next:      nil,
	VisitorID: nil,
}

func fiberConfigDefault(config ...FiberConfig) FiberConfig {
	if len(config) < 1 {
		return FiberConfigDefault
	}
	return config[0]
}

// NewFiberMiddleware records a hit once per request, after the handler
// returns. The hits go to the instance named in FiberConfig (or the
// package-level default instance if none is given — goal.Start must have
// been called for that one).
func NewFiberMiddleware(config ...FiberConfig) fiber.Handler {
	return func(c *fiber.Ctx) error {
		cfg := fiberConfigDefault(config...)
		inst := cfg.Instance
		if inst == nil {
			inst = goal.DefaultInstance()
		}
		if cfg.Next != nil && cfg.Next(c) {
			return c.Next()
		}
		extra := goal.RecordExtra{
			HitID: goal.GenHitID(),
		}
		// Sliding session cookie, mirroring GoalMiddleware.
		sessionID := c.Cookies(goal.SessionCookieName)
		if sessionID == "" {
			sessionID = goal.NewSessionID()
		}
		extra.SessionID = sessionID
		c.Cookie(&fiber.Cookie{
			Name:     goal.SessionCookieName,
			Value:    sessionID,
			Path:     "/",
			MaxAge:   goal.SessionCookieMaxAge,
			Secure:   cfg.Secure,
			SameSite: fiber.CookieSameSiteLaxMode,
		})
		if cfg.VisitorID != nil {
			extra.VisitorID = cfg.VisitorID(c)
		} else {
			// Persist a visitor cookie so server-side-only tracking still
			// gets unique visitors (mirrors GoalMiddleware).
			visitorID := c.Cookies(goal.VisitorCookieName)
			if visitorID == "" {
				visitorID = goal.NewVisitorID()
				c.Cookie(&fiber.Cookie{
					Name:     goal.VisitorCookieName,
					Value:    visitorID,
					Path:     "/",
					MaxAge:   goal.VisitorCookieMaxAge,
					HTTPOnly: true,
					Secure:   cfg.Secure,
					SameSite: fiber.CookieSameSiteLaxMode,
				})
			}
			extra.VisitorID = visitorID
		}
		c.Locals(inst.Config.GoalIDKey, extra.HitID)
		now := time.Now()
		if err := c.Next(); err != nil {
			return err
		}
		var req http.Request
		err := fasthttpadaptor.ConvertRequest(c.Context(), &req, true)
		if err != nil {
			return nil
		}
		extra.ResponseTime = time.Since(now).Milliseconds()
		inst.Record(&req, extra)
		return nil
	}
}
