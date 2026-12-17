-- The repo field cache (internal/cache). Request paths read the in-memory copy; these queries run
-- at startup and on a repo change.

-- A keyset page of every override in repo id order (startup load of the in-memory copy).
-- name: ListRepoCache :many
SELECT repo_id, fresh, stale, fixed FROM repo_cache WHERE repo_id > sqlc.arg(after) ORDER BY repo_id LIMIT sqlc.arg(limit);

-- name: SetRepoCache :exec
INSERT INTO repo_cache (repo_id, fresh, stale, fixed) VALUES (?, ?, ?, ?)
ON CONFLICT (repo_id) DO UPDATE SET fresh = excluded.fresh, stale = excluded.stale, fixed = excluded.fixed;

-- name: DeleteRepoCache :exec
DELETE FROM repo_cache WHERE repo_id = ?;
