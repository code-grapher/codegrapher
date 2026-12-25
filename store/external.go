package store

import (
	"database/sql"

	json "github.com/specscore/codegrapher/internal/jsoncompat"
	"github.com/specscore/codegrapher/model"
)

// InsertReferences records, in one transaction, the references of a file that
// resolution has yet to link and its uses of declarations of other modules.
// Repeated uses of one declaration by one node keep the first line.
func (s *Store) InsertReferences(unresolved []model.UnresolvedReference, external []model.ExternalReference) error {
	if len(unresolved)+len(external) == 0 {
		return nil
	}
	return s.Transaction(func(tx *sql.Tx) error {
		for _, r := range unresolved {
			if err := insertUnresolvedRef(tx, r); err != nil {
				return err
			}
		}
		return insertExternalRefs(tx, external)
	})
}

// insertExternalRefs writes a whole file's references with two statements:
// executing one per reference made indexing measurably slower.
func insertExternalRefs(tx *sql.Tx, refs []model.ExternalReference) error {
	if len(refs) == 0 {
		return nil
	}
	rows := make([][7]any, len(refs))
	for i, r := range refs {
		rows[i] = [7]any{r.Name, r.Receiver, r.Package, r.PackageName, r.FromNodeID, string(r.Kind), r.Line}
	}
	data, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT OR IGNORE INTO external_symbols (name, receiver, package, package_name)
		SELECT value->>0, value->>1, value->>2, value->>3 FROM json_each(?)`, string(data)); err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT OR IGNORE INTO external_refs (symbol_id, from_node_id, kind, line)
		SELECT s.id, r.value->>4, r.value->>5, r.value->>6 FROM json_each(?) r CROSS JOIN external_symbols s
		WHERE s.name = r.value->>0 AND s.receiver = r.value->>1 AND s.package = r.value->>2 AND s.package_name = r.value->>3
		ORDER BY r.key`, string(data))
	return err
}

const externalRefColumns = `r.from_node_id, s.package, s.package_name, s.receiver, s.name, r.kind, r.line`

// ExternalRefsByName returns the uses of external declarations with one of the
// given names.
func (s *Store) ExternalRefsByName(names []string) ([]model.ExternalReference, error) {
	return s.externalRefs(`s.name`, names)
}

// ExternalRefsFrom returns the external declarations that the given nodes use.
func (s *Store) ExternalRefsFrom(nodeIDs []string) ([]model.ExternalReference, error) {
	return s.externalRefs(`r.from_node_id`, nodeIDs)
}

// AllExternalRefs returns every use of an external declaration.
func (s *Store) AllExternalRefs() ([]model.ExternalReference, error) {
	return scanExternalRefs(s.db.Query(`SELECT ` + externalRefColumns + `
		FROM external_refs r JOIN external_symbols s ON r.symbol_id = s.id
		ORDER BY r.from_node_id, s.id, r.kind`))
}

func (s *Store) externalRefs(column string, values []string) ([]model.ExternalReference, error) {
	if len(values) == 0 {
		return nil, nil
	}
	data, err := json.Marshal(values)
	if err != nil {
		return nil, err
	}
	return scanExternalRefs(s.db.Query(`SELECT `+externalRefColumns+`
		FROM external_symbols s JOIN external_refs r ON r.symbol_id = s.id
		WHERE `+column+` IN (SELECT value FROM json_each(?))
		ORDER BY r.from_node_id, s.id, r.kind`, string(data)))
}

func scanExternalRefs(rows *sql.Rows, err error) ([]model.ExternalReference, error) {
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []model.ExternalReference
	for rows.Next() {
		var r model.ExternalReference
		var kind string
		if err := rows.Scan(&r.FromNodeID, &r.Package, &r.PackageName, &r.Receiver, &r.Name, &kind, &r.Line); err != nil {
			return nil, err
		}
		r.Kind = model.EdgeKind(kind)
		out = append(out, r)
	}
	return out, rows.Err()
}
