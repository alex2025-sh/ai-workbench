// Command demodb 为 deploy/demo.sh 准备独立的 demo 库，不依赖 mysql 命令行。只在本地使用。
package main

import (
	"database/sql"
	"flag"
	"log"
	"os"
	"path/filepath"

	_ "github.com/go-sql-driver/mysql"
)

func main() {
	reset := flag.Bool("reset", false, "drop the demo databases first")
	flag.Parse()
	base := os.Getenv("WB_MYSQL") + "/"
	admin := open(base + "?multiStatements=true")
	for name, glob := range map[string]string{"wb_plugin_demo": "deploy/sql/*.sql", "wb_plugin_demo_biz": "deploy/mock/appeal.sql"} {
		if *reset {
			exec(admin, "DROP DATABASE IF EXISTS "+name)
		}
		var n int
		if err := admin.QueryRow("SELECT count(*) FROM information_schema.schemata WHERE schema_name = ?", name).Scan(&n); err != nil {
			log.Fatal(err)
		}
		if n > 0 {
			log.Printf("demodb: %s exists, keeping it", name)
			continue
		}
		exec(admin, "CREATE DATABASE "+name+" CHARACTER SET utf8mb4")
		db := open(base + name + "?multiStatements=true")
		files, _ := filepath.Glob(glob)
		for _, f := range files {
			raw, err := os.ReadFile(f)
			if err != nil {
				log.Fatal(err)
			}
			exec(db, string(raw))
		}
		log.Printf("demodb: created %s", name)
	}
}

func open(dsn string) *sql.DB {
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		log.Fatal(err)
	}
	return db
}

func exec(db *sql.DB, q string) {
	if _, err := db.Exec(q); err != nil {
		log.Fatal(err)
	}
}
