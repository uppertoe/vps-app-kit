package sqlitex

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io/fs"
)

// Applied reports whether every migration in fsys has run against db, for
// an app's readiness check. It returns an error naming the first migration
// that has not run, or that has changed since it ran.
//
// A migration recorded in the database but absent from fsys is not an
// error. During a blue/green deploy the version still serving sees the
// candidate's newer migrations, and must stay ready while it drains; that
// is safe only because a schema change in such a deploy is backward
// compatible (expand first, contract in a later release).
func Applied(ctx context.Context, db *sql.DB, fsys fs.FS) error {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return err
	}
	rows, err := db.QueryContext(ctx, `SELECT name, sha256 FROM kit_migrations`)
	if err != nil {
		return fmt.Errorf("sqlitex: migrations have not run: %w", err)
	}
	applied := map[string]string{}
	for rows.Next() {
		var n, h string
		if err := rows.Scan(&n, &h); err != nil {
			rows.Close()
			return err
		}
		applied[n] = h
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || !migrationName.MatchString(e.Name()) {
			continue
		}
		b, err := fs.ReadFile(fsys, e.Name())
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		prev, ok := applied[e.Name()]
		switch {
		case !ok:
			return fmt.Errorf("sqlitex: migration %s has not run", e.Name())
		case prev != hex.EncodeToString(sum[:]):
			return fmt.Errorf("sqlitex: migration %s has changed since it ran", e.Name())
		}
	}
	return nil
}
