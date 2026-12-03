//go:build ignore

// oidc_admin inspects and repairs OAuth identity bindings.
//
//	go run oidc_admin.go list
//	go run oidc_admin.go drop-oidc            # delete every provider='oidc' binding
//	go run oidc_admin.go drop-user <user_id>  # delete one account and its bindings
//
// Why this exists: an OAuth login whose identity is already bound always resolves
// to that binding, even after the provider starts reporting a verified email. To
// make a fresh login take the "merge by verified email" path, the stale binding
// has to go first.
package main

import (
	"database/sql"
	"fmt"
	"os"

	_ "modernc.org/sqlite"
)

func main() {
	dsn := os.Getenv("METADATA_DSN")
	if dsn == "" {
		dsn = "file:/data/readest.db"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		fmt.Println("open:", err)
		os.Exit(1)
	}
	defer db.Close()

	cmd := "list"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}

	switch cmd {
	case "list":
		fmt.Println("=== user_identities ===")
		rows, err := db.Query(`SELECT provider, subject, user_id, COALESCE(email,'') FROM user_identities ORDER BY provider, subject`)
		if err != nil {
			fmt.Println("query:", err)
			os.Exit(1)
		}
		n := 0
		for rows.Next() {
			var p, s, u, e string
			if err := rows.Scan(&p, &s, &u, &e); err == nil {
				if len(s) > 16 {
					s = s[:16] + "..."
				}
				fmt.Printf("  %-8s %-20s -> %s  (%s)\n", p, s, u, e)
				n++
			}
		}
		rows.Close()
		if n == 0 {
			fmt.Println("  (none)")
		}

		fmt.Println("=== users ===")
		urows, err := db.Query(`SELECT id, email, COALESCE(plan,''), created_at FROM users ORDER BY created_at`)
		if err != nil {
			fmt.Println("query:", err)
			os.Exit(1)
		}
		for urows.Next() {
			var id, email, plan, created string
			if err := urows.Scan(&id, &email, &plan, &created); err == nil {
				fmt.Printf("  %s  %-42s %-6s %s\n", id, email, plan, created)
			}
		}
		urows.Close()

	case "drop-oidc":
		res, err := db.Exec(`DELETE FROM user_identities WHERE provider = 'oidc'`)
		if err != nil {
			fmt.Println("delete:", err)
			os.Exit(1)
		}
		n, _ := res.RowsAffected()
		fmt.Printf("dropped %d oidc binding(s)\n", n)

	case "drop-user":
		if len(os.Args) < 3 {
			fmt.Println("usage: drop-user <user_id>")
			os.Exit(2)
		}
		uid := os.Args[2]
		// Order matters only for readability; every table is keyed by user_id.
		for _, stmt := range []string{
			`DELETE FROM user_identities WHERE user_id = ?`,
			`DELETE FROM user_sessions WHERE user_id = ?`,
			`DELETE FROM translation_usage WHERE user_id = ?`,
			`DELETE FROM books WHERE user_id = ?`,
			`DELETE FROM notes WHERE user_id = ?`,
			`DELETE FROM configs WHERE user_id = ?`,
			`DELETE FROM replicas WHERE user_id = ?`,
			`DELETE FROM users WHERE id = ?`,
		} {
			if _, err := db.Exec(stmt, uid); err != nil {
				// A missing table is fine; a real error is not.
				fmt.Printf("  warn: %v\n", err)
			}
		}
		fmt.Printf("dropped user %s\n", uid)

	default:
		fmt.Println("unknown command:", cmd)
		os.Exit(2)
	}
}
