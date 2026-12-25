package store

import (
	"database/sql"
	"fmt"
)

// CoverageRow is a per-file line-coverage record (the `coverage` table). It is
// the store's own row type so the store package stays free of any dependency on
// the coverage package (which itself imports store); the coverage package
// converts to/from its own coverage.FileCoverage.
//
// Ranges is the RLE JSON string exactly as stored ([[start,end,"hit"|"miss"],…]);
// the store treats it as an opaque blob.
type CoverageRow struct {
	FilePath            string
	ContentHash         string
	Mode                string
	Ranges              string
	Blocks              string
	StatementsCovered   int
	StatementsUncovered int
	Ref                 string
	LinesCovered        int
	LinesUncovered      int
	PctCovered          float64
	RunAt               int64
}

// NodeCoverageRow is a per-function innermost-attributed coverage record (the
// `node_coverage` table). Store-local row type, see CoverageRow.
type NodeCoverageRow struct {
	NodeID              string
	ContentHash         string
	LinesCovered        int
	LinesUncovered      int
	StatementsCovered   int
	StatementsUncovered int
	Ref                 string
	PctCovered          float64
	RunAt               int64
}

// ReplaceCoverage writes one ingest atomically. Per-node rows for the affected
// files are reset first so a new profile cannot leave old function counts.
func (s *Store) ReplaceCoverage(files []CoverageRow, nodes []NodeCoverageRow) error {
	return s.Transaction(func(tx *sql.Tx) error {
		for _, f := range files {
			if _, err := tx.Exec(`DELETE FROM node_coverage WHERE node_id IN (SELECT id FROM nodes WHERE file_path = ?)`, f.FilePath); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT OR REPLACE INTO coverage
				(file_path, content_hash, mode, ranges, blocks, lines_covered, lines_uncovered, statements_covered, statements_uncovered, pct_covered, run_at, ref)
				VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`, f.FilePath, f.ContentHash, f.Mode, f.Ranges, f.Blocks, f.LinesCovered, f.LinesUncovered, f.StatementsCovered, f.StatementsUncovered, f.PctCovered, f.RunAt, f.Ref); err != nil {
				return err
			}
		}
		for _, n := range nodes {
			if _, err := tx.Exec(`INSERT OR REPLACE INTO node_coverage
				(node_id, content_hash, lines_covered, lines_uncovered, statements_covered, statements_uncovered, pct_covered, run_at, ref)
				VALUES (?,?,?,?,?,?,?,?,?)`, n.NodeID, n.ContentHash, n.LinesCovered, n.LinesUncovered, n.StatementsCovered, n.StatementsUncovered, n.PctCovered, n.RunAt, n.Ref); err != nil {
				return err
			}
		}
		return nil
	})
}

// PutCoverage replaces the per-file coverage rows for the given files in one
// transaction. Each row's file_path overwrites any prior record for that file.
func (s *Store) PutCoverage(rows []CoverageRow) error {
	return s.Transaction(func(tx *sql.Tx) error {
		for _, r := range rows {
			if _, err := tx.Exec(`
				INSERT OR REPLACE INTO coverage
				(file_path, content_hash, mode, ranges, blocks, lines_covered, lines_uncovered, statements_covered, statements_uncovered, pct_covered, run_at, ref)
				VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
				r.FilePath, r.ContentHash, r.Mode, r.Ranges, r.Blocks,
				r.LinesCovered, r.LinesUncovered, r.StatementsCovered, r.StatementsUncovered, r.PctCovered, r.RunAt, r.Ref,
			); err != nil {
				return err
			}
		}
		return nil
	})
}

// PutNodeCoverage replaces the per-node coverage rows in one transaction. Rows
// whose node_id is absent from `nodes` are skipped (the FK would otherwise
// reject them); callers attribute only to nodes that exist.
func (s *Store) PutNodeCoverage(rows []NodeCoverageRow) error {
	return s.Transaction(func(tx *sql.Tx) error {
		for _, r := range rows {
			if _, err := tx.Exec(`
				INSERT OR REPLACE INTO node_coverage
				(node_id, content_hash, lines_covered, lines_uncovered, statements_covered, statements_uncovered, pct_covered, run_at, ref)
				VALUES (?,?,?,?,?,?,?,?,?)`,
				r.NodeID, r.ContentHash, r.LinesCovered, r.LinesUncovered, r.StatementsCovered, r.StatementsUncovered, r.PctCovered, r.RunAt, r.Ref,
			); err != nil {
				return err
			}
		}
		return nil
	})
}

// DropOrphanCoverage deletes the per-node rows that a rebuild after Clear did not
// take over: those of vanished functions and of changed files. The per-file rows
// of these files stay and mark them as stale, as after an incremental update.
func (s *Store) DropOrphanCoverage() error {
	_, err := s.db.Exec(`DELETE FROM node_coverage WHERE NOT EXISTS (
		SELECT 1 FROM nodes JOIN files ON files.path = nodes.file_path
		WHERE nodes.id = node_coverage.node_id AND files.content_hash = node_coverage.content_hash)`)
	return err
}

// ProtectCoverage gives up WithFastWrites on a store that holds coverage: a
// crash must not corrupt data that no rebuild brings back.
func (s *Store) ProtectCoverage() error {
	if !s.fastWrites {
		return nil
	}
	var held bool
	if err := s.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM coverage) OR EXISTS (SELECT 1 FROM node_coverage)`).Scan(&held); err != nil || !held {
		return err
	}
	var mode string
	if err := s.db.QueryRow(`PRAGMA journal_mode=DELETE`).Scan(&mode); err != nil {
		return fmt.Errorf("store: protect coverage in %s: %w", s.path, err)
	}
	if err := requireJournalMode(s.path, "delete", mode); err != nil {
		return err
	}
	if _, err := s.db.Exec(`PRAGMA synchronous=NORMAL`); err != nil {
		return fmt.Errorf("store: protect coverage in %s: %w", s.path, err)
	}
	s.fastWrites = false
	return nil
}

// GetAllCoverage returns every per-file coverage row ordered by file path.
func (s *Store) GetAllCoverage() ([]CoverageRow, error) {
	rows, err := s.db.Query(`
		SELECT file_path, content_hash, mode, ranges, blocks, lines_covered, lines_uncovered, statements_covered, statements_uncovered, pct_covered, run_at, ref
		FROM coverage ORDER BY file_path`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []CoverageRow
	for rows.Next() {
		var r CoverageRow
		if err := rows.Scan(&r.FilePath, &r.ContentHash, &r.Mode, &r.Ranges, &r.Blocks,
			&r.LinesCovered, &r.LinesUncovered, &r.StatementsCovered, &r.StatementsUncovered, &r.PctCovered, &r.RunAt, &r.Ref); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetCoverageByFile returns the coverage row for a file, or nil if absent.
func (s *Store) GetCoverageByFile(filePath string) (*CoverageRow, error) {
	var r CoverageRow
	err := s.db.QueryRow(`
		SELECT file_path, content_hash, mode, ranges, blocks, lines_covered, lines_uncovered, statements_covered, statements_uncovered, pct_covered, run_at, ref
		FROM coverage WHERE file_path = ?`, filePath).Scan(
		&r.FilePath, &r.ContentHash, &r.Mode, &r.Ranges, &r.Blocks,
		&r.LinesCovered, &r.LinesUncovered, &r.StatementsCovered, &r.StatementsUncovered, &r.PctCovered, &r.RunAt, &r.Ref)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// GetAllNodeCoverage returns every per-node coverage row ordered by node id.
func (s *Store) GetAllNodeCoverage() ([]NodeCoverageRow, error) {
	rows, err := s.db.Query(`
		SELECT node_id, content_hash, lines_covered, lines_uncovered, statements_covered, statements_uncovered, pct_covered, run_at, ref
		FROM node_coverage ORDER BY node_id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []NodeCoverageRow
	for rows.Next() {
		var r NodeCoverageRow
		if err := rows.Scan(&r.NodeID, &r.ContentHash, &r.LinesCovered,
			&r.LinesUncovered, &r.StatementsCovered, &r.StatementsUncovered, &r.PctCovered, &r.RunAt, &r.Ref); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
