package goal

import (
	"fmt"
	"net/http"
	"net/netip"
	"strings"

	"github.com/oschwald/maxminddb-golang/v2"
)

// geoDB resolves IP addresses to a country code. Optional: a nil *geoDB
// returns "" for every lookup, which is what an instance without GeoIPDB
// configured uses.
type geoDB struct {
	reader *maxminddb.Reader
}

// openGeoDB opens a MaxMind-format database (MMDB) at path. Both the
// commercial GeoIP2/GeoLite2 country databases and the free DB-IP Country
// Lite database use this format.
func openGeoDB(path string) (*geoDB, error) {
	r, err := maxminddb.Open(path)
	if err != nil {
		return nil, fmt.Errorf("goal: open geo database %q: %w", path, err)
	}
	return &geoDB{reader: r}, nil
}

func (g *geoDB) Close() error {
	if g == nil || g.reader == nil {
		return nil
	}
	return g.reader.Close()
}

// countryRecord is the subset of an MMDB country record we read. DB-IP and
// MaxMind both put the ISO 3166-1 alpha-2 code at country.iso_code.
type countryRecord struct {
	Country struct {
		ISOCode string `maxminddb:"iso_code"`
	} `maxminddb:"country"`
}

// lookup returns the ISO 3166-1 alpha-2 country code for ip, or "" when the
// address is unparseable, private, or absent from the database.
func (g *geoDB) lookup(ip string) string {
	if g == nil || g.reader == nil || ip == "" {
		return ""
	}
	addr, err := netip.ParseAddr(ip)
	if err != nil || !addr.IsGlobalUnicast() {
		return ""
	}
	res := g.reader.Lookup(addr)
	if !res.Found() {
		return ""
	}
	var rec countryRecord
	if err := res.Decode(&rec); err != nil {
		return ""
	}
	return strings.ToUpper(rec.Country.ISOCode)
}

// countryFor resolves the request's country from its client IP. The lookup
// happens before the IP is hashed for storage: a daily-salted hash cannot be
// geolocated, and the country is the only geographic fact we keep.
func (i *Instance) countryFor(r *http.Request) string {
	if i.geo == nil {
		return ""
	}
	return i.geo.lookup(i.clientIP(r))
}
