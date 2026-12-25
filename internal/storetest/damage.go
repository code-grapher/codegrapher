// Package storetest helps to test how readers treat a damaged index.
package storetest

import (
	"bytes"
	"database/sql"
	"os"
	"testing"

	_ "modernc.org/sqlite" // the driver of package store
)

// Tables are the tables that DamageTable is worth trying on.
var Tables = []string{"nodes", "edges", "files", "nodes_fts_data", "node_coverage", "trace_nodes", "trace_edges"}

// DamageTable overwrites the roots of a table and of its indexes in the
// databases, so that every read of the table fails while they still open.
// Nothing may have the databases open.
func DamageTable(t testing.TB, table string, databases ...string) {
	t.Helper()
	for _, path := range databases {
		pageSize, roots := rootPages(t, path, table)
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, root := range roots {
			if _, err := f.WriteAt(bytes.Repeat([]byte{0xff}, int(pageSize)), (root-1)*pageSize); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func rootPages(t testing.TB, path, table string) (pageSize int64, roots []int64) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.QueryRow("PRAGMA page_size").Scan(&pageSize); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query("SELECT rootpage FROM sqlite_master WHERE tbl_name = ? AND rootpage > 0", table)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var root int64
		if err := rows.Scan(&root); err != nil {
			t.Fatal(err)
		}
		roots = append(roots, root)
	}
	if err := rows.Err(); err != nil || len(roots) == 0 {
		t.Fatalf("%s has no table %s: %v", path, table, err)
	}
	return pageSize, roots
}
