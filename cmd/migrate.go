package main

import (
	"fmt"
	"os"

	"github.com/sandro/go-sqlite-lite/slite"
	sliteimigrate "github.com/sandro/go-sqlite-lite/slite/imigrate"
	"github.com/sandro/imigrate"
)

func main() {
	pool, err := slite.NewDBPool("db.sqlite3", 1)
	if err != nil {
		fmt.Fprintln(os.Stderr, "goal-migrate:", err)
		os.Exit(1)
	}
	defer pool.Close()

	fsys := os.DirFS(".")
	migrator := imigrate.NewIMigrator(sliteimigrate.NewDB(pool), fsys)
	if err := imigrate.CLI(migrator); err != nil {
		os.Exit(1)
	}
}
