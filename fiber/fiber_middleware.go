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

// FiberConfig configures the middleware. GoalIDKey overrides the request-
// context key the hit ID is stored under (defaults to goal.Config.GoalIDKey).
type FiberConfig struct {
	Next      func(c *fiber.Ctx) bool
	VisitorID func(c *fiber.Ctx) string
	// Secure sets the Secure flag on cookies. Set when serving behind HTTPS.
	Secure bool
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
// returns, using the package-level goal instance (goal.Start must have been
// called).
func NewFiberMiddleware(config ...FiberConfig) fiber.Handler {
	return func(c *fiber.Ctx) error {
		cfg := fiberConfigDefault(config...)
		if cfg.Next != nil && cfg.Next(c) {
			return c.Next()
		}
		extra := goal.RecordExtra{
			HitID: goal.GenHitID(),
		}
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
		c.Locals(goal.Config.GoalIDKey, extra.HitID)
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
		goal.Record(&req, extra)
		return nil
	}
}
