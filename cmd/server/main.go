// Command goal runs a self-hosted goal analytics server: the beacon
// collector, stats API, and dashboard UI, all from a single binary.
//
// Usage:
//
//	goal [flags]
//
// Flags:
//
//	-addr            listen address (default ":8080")
//	-db              SQLite database path (default "goal.sqlite3")
//	-secure          set Secure flag on cookies (use behind HTTPS)
//	-token           protect dashboard + stats API with this token (HTTP Basic password)
//	-trust-proxy     trust X-Forwarded-For / X-Real-IP / True-Client-IP (only behind your own reverse proxy)
//	-hash-ip         store daily-salted SHA-256 of visitor IPs instead of raw IPs
//	-retention-days  keep raw hits for N days, 0 = forever (summary tables always kept)
package main

import (
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/sandro/goal"
)

func main() {
	addr := flag.String("addr", ":8080", "listen address")
	db := flag.String("db", "goal.sqlite3", "SQLite database path")
	secure := flag.Bool("secure", false, "set Secure flag on cookies (use behind HTTPS)")
	token := flag.String("token", "", "protect dashboard + stats API with this token (HTTP Basic password)")
	trustProxy := flag.Bool("trust-proxy", false, "trust X-Forwarded-For / X-Real-IP / True-Client-IP (only behind your own reverse proxy)")
	hashIPs := flag.Bool("hash-ip", false, "store daily-salted SHA-256 of visitor IPs instead of raw IPs")
	retentionDays := flag.Int("retention-days", 0, "keep raw hits for N days, 0 = forever (summary tables always kept)")
	geoIP := flag.String("geoip", "", "path to a MaxMind-format (MMDB) country database; empty disables country lookup")
	flag.Parse()

	cfg := goal.DefaultServerConfig()
	cfg.Addr = *addr
	cfg.DBPath = *db
	cfg.Secure = *secure
	cfg.Token = *token
	cfg.TrustProxy = *trustProxy
	cfg.HashIPs = *hashIPs
	cfg.RetentionDays = *retentionDays
	cfg.GeoIPDB = *geoIP

	srv, err := goal.NewServer(cfg)
	if err != nil {
		log.Fatalf("goal: failed to open database: %v", err)
	}
	if err := srv.Start(); err != nil {
		log.Fatalf("goal: failed to start: %v", err)
	}
	defer srv.Stop()

	log.Println("goal: started on", srv.ServeURL(), "(dashboard at /dashboard)")

	// Block until SIGINT/SIGTERM.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh

	log.Println("goal: shutting down…")
}
