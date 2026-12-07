package good

// None of these may be flagged by the sql rule.
var (
	_ = `INSERT INTO notes(body, created_at) VALUES (?, ?) RETURNING id`
	_ = `SELECT id FROM notes WHERE created_at > ? ORDER BY created_at`
	_ = "The pragma here is to keep things simple."
	_ = "Bookings open now."
	_ = `SELECT date(?) AS day`
	_ = `SELECT current_user_id FROM sessions_view`
	_ = "sqlite is the database"
)
