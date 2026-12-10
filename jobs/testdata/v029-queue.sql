-- Queue schema from Circuit 1776756a, before v0.30 alias removal.
CREATE TABLE IF NOT EXISTS kit_jobs (
	id INTEGER PRIMARY KEY,
	kind TEXT NOT NULL,
	payload BLOB NOT NULL,
	idem_key TEXT UNIQUE,
	state TEXT NOT NULL CHECK (state IN ('queued', 'running', 'done', 'failed')),
	attempts INTEGER NOT NULL DEFAULT 0,
	max_attempts INTEGER NOT NULL,
	run_at INTEGER NOT NULL,
	locked_by TEXT,
	locked_until INTEGER,
	last_error TEXT,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	tenant TEXT,
	ephemeral INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS kit_jobs_due ON kit_jobs (state, run_at);
