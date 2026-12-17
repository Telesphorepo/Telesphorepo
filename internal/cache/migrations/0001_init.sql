-- 0001_init.sql. db.Init runs this file once, in one transaction with foreign keys off and
-- checked before the commit. Every statement can run twice. Once a release has applied it, never
-- change it: add the next migration instead.

-- Cache module schema: the repo field cache, the times of a repo's Cache-Control header that
-- replace the server's (internal/cachecontrol). A row exists only for a repo that sets at least
-- one; a NULL time is the server's. Seconds, 0 or more. References repos of the kernel schema.
CREATE TABLE IF NOT EXISTS repo_cache (
  repo_id INTEGER PRIMARY KEY REFERENCES repos(id) ON DELETE CASCADE,
  fresh   INTEGER,
  stale   INTEGER,
  fixed   INTEGER
) STRICT;
