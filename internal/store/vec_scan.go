package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// VecRow is one chunk_vec row. Embedding holds the little-endian float32
// vector and is only valid during the callback that receives it. The
// metadata fields are filled when a filter or VecFilter.Meta asks for them.
type VecRow struct {
	ID        int64
	Embedding []byte
	SessionID string
	Project   string
	Kind      string
	Role      string
	TS        int64
}

// VecFilter selects chunk_vec rows by their metadata columns (equality, and
// ts >= Since when Since != 0) and, when IDs is not nil, by id.
type VecFilter struct {
	Project, Kind, Role string
	Since               int64
	IDs                 map[int64]bool
	// Dims, when set, is checked against the stored vector size.
	Dims int
	// Meta asks for the metadata columns even when no filter needs them.
	Meta bool
}

func (f VecFilter) match(r *VecRow) bool {
	return (f.Project == "" || r.Project == f.Project) &&
		(f.Kind == "" || r.Kind == f.Kind) &&
		(f.Role == "" || r.Role == f.Role) &&
		(f.Since == 0 || r.TS >= f.Since)
}

// ScanVectors calls fn for every chunk_vec row that f selects, from the plain
// table or, in an archive not converted yet, from the shadow tables of the
// vec0 table of earlier versions. q should be one transaction (or a
// connection that is not written meanwhile) so all rows come from one
// snapshot.
func ScanVectors(ctx context.Context, q Querier, f VecFilter, fn func(*VecRow) error) error {
	l, ddl, err := vecLayout(ctx, q)
	if err != nil {
		return err
	}
	switch l {
	case VecLegacy:
		return scanLegacy(ctx, q, ddl, f, fn)
	case VecTable:
		if f.Dims > 0 {
			if d := ddlDims(ddl); d > 0 && d != f.Dims {
				return fmt.Errorf("vector size %d, chunk_vec stores %d", f.Dims, d)
			}
		}
		return scanTable(ctx, q, "chunk_vec", f, fn)
	}
	return nil
}

func scanTable(ctx context.Context, q Querier, table string, f VecFilter, fn func(*VecRow) error) error {
	// Without filters or Meta only the vectors are read (faster on a large table).
	withMeta := f.Meta || f.Project != "" || f.Kind != "" || f.Role != "" || f.Since != 0
	base := `SELECT id, embedding, session_id, project, kind, role, ts FROM ` + table
	if !withMeta {
		base = `SELECT id, embedding FROM ` + table
	}
	var where []string
	var args []any
	for _, c := range []struct{ col, v string }{{"project", f.Project}, {"kind", f.Kind}, {"role", f.Role}} {
		if c.v != "" {
			where = append(where, c.col+` = ?`)
			args = append(args, c.v)
		}
	}
	if f.Since != 0 {
		where = append(where, `ts >= ?`)
		args = append(args, f.Since)
	}
	run := func(extra string, extraArgs []any) error {
		w := append(append([]string{}, where...), extra)
		if extra == "" {
			w = w[:len(w)-1]
		}
		query := base
		if len(w) > 0 {
			query += ` WHERE ` + strings.Join(w, ` AND `)
		}
		row := &VecRow{}
		return eachRow(ctx, q, query, append(append([]any{}, args...), extraArgs...), func(r *sql.Rows) error {
			var emb sql.RawBytes
			var sid, proj, kind, role sql.NullString
			var ts sql.NullInt64
			if !withMeta {
				if err := r.Scan(&row.ID, &emb); err != nil {
					return err
				}
				row.Embedding = emb
				return fn(row)
			}
			if err := r.Scan(&row.ID, &emb, &sid, &proj, &kind, &role, &ts); err != nil {
				return err
			}
			row.Embedding, row.SessionID, row.Project, row.Kind, row.Role, row.TS = emb, sid.String, proj.String, kind.String, role.String, ts.Int64
			return fn(row)
		})
	}
	if f.IDs == nil {
		return run("", nil)
	}
	ids := make([]any, 0, len(f.IDs))
	for id, ok := range f.IDs {
		if ok {
			ids = append(ids, id)
		}
	}
	const batch = 500
	for i := 0; i < len(ids); i += batch {
		part := ids[i:min(i+batch, len(ids))]
		if err := run(`id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(part)), ",")+`)`, part); err != nil {
			return err
		}
	}
	return nil
}
