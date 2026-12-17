// Module goal/fiber is a nested module so the Fiber middleware's dependency
// on github.com/gofiber/fiber/v2 does not leak into the root goal module:
// consumers of github.com/sandro/goal (the net/http middleware, beacon,
// dashboard) don't pay for Fiber or fasthttp in their dependency graph.
//
// The `replace` points at the parent checkout for local development. When
// both modules are published, drop the replace and require a tagged version
// of github.com/sandro/goal instead.
module github.com/sandro/goal/fiber

go 1.25.0

require (
	github.com/gofiber/fiber/v2 v2.52.0
	github.com/sandro/goal v0.0.0
	github.com/valyala/fasthttp v1.51.0
)

require (
	github.com/andybalholm/brotli v1.0.5 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/klauspost/compress v1.17.0 // indirect
	github.com/mattn/go-colorable v0.1.13 // indirect
	github.com/mattn/go-isatty v0.0.20 // indirect
	github.com/mattn/go-runewidth v0.0.15 // indirect
	github.com/oschwald/maxminddb-golang/v2 v2.6.0 // indirect
	github.com/rivo/uniseg v0.2.0 // indirect
	github.com/sandro/go-sqlite-lite v0.0.0-20260706013947-6bc5aef5c099 // indirect
	github.com/sandro/imigrate v0.0.0-20260623151050-58ce45fae4b0 // indirect
	github.com/valyala/bytebufferpool v1.0.0 // indirect
	github.com/valyala/tcplisten v1.0.0 // indirect
	golang.org/x/sys v0.47.0 // indirect
	zgo.at/isbot v1.0.0 // indirect
)

replace github.com/sandro/goal => ../
