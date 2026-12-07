-- Reviewer fixture for C1. The body of every row is a unique marker, so a
-- test can say exactly which rows a reader reached.
--
-- People: in alpha, owner@, peer@ and admin@ (administrator); in beta,
-- owner@ again (the same address in two workspaces) and boss@
-- (administrator).
--
-- Rows whose tenant is NULL on a table that is not a baseline, '', upper
-- case, padded, or numeric-looking must be unreachable by every reader.
INSERT INTO requests(id, author_email, workspace, body) VALUES
  (1, 'owner@example.org', 'alpha', 'req-a-owner'),
  (2, 'peer@example.org',  'alpha', 'req-a-peer'),
  (3, 'owner@example.org', 'beta',  'req-b-owner'),
  (4, 'boss@example.org',  'beta',  'req-b-boss'),
  (5, 'owner@example.org', NULL,    'req-null'),
  (6, 'owner@example.org', '',      'req-empty'),
  (7, 'owner@example.org', 'ALPHA', 'req-upper'),
  (8, 'owner@example.org', 'alpha ', 'req-padded'),
  (9, 'owner@example.org', '100',   'req-100'),
  (10, 'owner@example.org', 'alpha' || char(0), 'req-nul');
INSERT INTO comments(id, request_id, workspace, body) VALUES
  (1, 1, 'alpha', 'com-a'),
  (2, 3, 'beta',  'com-b'),
  (3, 1, 'beta',  'com-mismatch-under-alpha'),
  (4, 3, 'alpha', 'com-mismatch-under-beta'),
  (5, 1, NULL,    'com-null-under-alpha');
INSERT INTO resources(id, workspace, body) VALUES
  (1, NULL,    'res-baseline'),
  (2, 'alpha', 'res-a'),
  (3, 'beta',  'res-b'),
  (4, '',      'res-empty');
INSERT INTO bookings(id, resource_id, booker_email, workspace, body) VALUES
  (1, 1, 'owner@example.org', 'alpha', 'book-a-on-baseline'),
  (2, 1, 'owner@example.org', 'beta',  'book-b-on-baseline'),
  (3, 2, 'owner@example.org', 'alpha', 'book-a-on-a'),
  (4, 2, 'owner@example.org', 'beta',  'book-b-on-a');
INSERT INTO recipes(id, author_email, workspace, shared, body) VALUES
  (1, 'owner@example.org', 'alpha', 1, 'rec-a-shared'),
  (2, 'owner@example.org', 'beta',  1, 'rec-b-shared'),
  (3, 'peer@example.org',  'alpha', 0, 'rec-a-peer-private'),
  (4, 'peer@example.org',  NULL,    1, 'rec-null-shared');
INSERT INTO notices(id, workspace, body) VALUES
  (1, 'alpha', 'not-a'),
  (2, 'beta',  'not-b'),
  (3, NULL,    'not-null');
INSERT INTO loans(id, borrower_email, lent_by, workspace, body) VALUES
  (1, 'owner@example.org', 'admin@example.org', 'alpha', 'loan-a'),
  (2, 'owner@example.org', 'boss@example.org',  'beta',  'loan-b');
