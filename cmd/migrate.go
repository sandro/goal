package main

import (
	"os"

	"github.com/sandro/go-sqlite-lite/sqx"
	"github.com/sandro/imigrate"
)

func main() {
	myDB := sqx.NewConn("file:db.sqlite3", false)
	fsys := os.DirFS(".")
	migrator := imigrate.NewIMigrator(myDB, fsys)
	if err := imigrate.CLI(migrator); err != nil {
		os.Exit(1)
	}
}
