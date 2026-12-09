-- Reviewer fixture for C1: every team column is declared TEXT.
CREATE TABLE requests (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, team TEXT, body TEXT NOT NULL);
CREATE TABLE comments (id INTEGER PRIMARY KEY, request_id INTEGER NOT NULL REFERENCES requests(id) ON DELETE CASCADE, team TEXT, body TEXT NOT NULL);
CREATE TABLE resources (id INTEGER PRIMARY KEY, team TEXT, body TEXT NOT NULL);
CREATE TABLE bookings (id INTEGER PRIMARY KEY, resource_id INTEGER NOT NULL REFERENCES resources(id) ON DELETE CASCADE, booker_email TEXT NOT NULL, team TEXT, body TEXT NOT NULL);
CREATE TABLE recipes (id INTEGER PRIMARY KEY, author_email TEXT NOT NULL, team TEXT, shared INTEGER NOT NULL DEFAULT 0, body TEXT NOT NULL);
CREATE TABLE notices (id INTEGER PRIMARY KEY, team TEXT, body TEXT NOT NULL);
CREATE TABLE loans (id INTEGER PRIMARY KEY, borrower_email TEXT NOT NULL, lent_by TEXT NOT NULL, team TEXT, body TEXT NOT NULL);
