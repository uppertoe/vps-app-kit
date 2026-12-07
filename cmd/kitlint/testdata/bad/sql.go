package bad

// Each statement below must be flagged by the sql rule, once.
var (
	_ = `PRAGMA foreign_keys = OFF`
	_ = "pragma main.journal_mode=DELETE"
	_ = `SELECT name FROM pragma_table_info(?)`
	_ = `SELECT name FROM sqlite_master WHERE type = 'table'`
	_ = `SELECT sql FROM SQLITE_SCHEMA`
	_ = `SELECT * FROM sqlite_temp_master`
	_ = `INSERT INTO notes(at) VALUES (datetime('now'))`
	_ = `UPDATE notes SET at = strftime('%s', 'now')`
	_ = `SELECT unixepoch()`
	_ = `INSERT INTO notes(at) VALUES (CURRENT_TIMESTAMP)`
	_ = "PRAG" + "MA synchronous=OFF"
	_ = ("SELECT * FROM sqlite_" + "schema")
)
