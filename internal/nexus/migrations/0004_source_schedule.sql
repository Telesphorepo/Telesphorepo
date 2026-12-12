-- Per-source Nexus sync schedule: replaces the global nexus.sync_interval setting so each
-- Nexus instance controls its own cadence (default 900 s = 15 m, minimum 60 s = 1 m, 0 = manual
-- only). next_sync_at is 0 when cut over, manual-only, or before the first sync; >0 is the epoch
-- second when the next scheduled sync is due, indexed by nexus_source_schedules_due.

CREATE TABLE IF NOT EXISTS nexus_source_schedules (
  source_id             INTEGER PRIMARY KEY REFERENCES nexus_sources(id) ON DELETE CASCADE,
  sync_interval_seconds INTEGER NOT NULL DEFAULT 900 CHECK (sync_interval_seconds = 0 OR sync_interval_seconds >= 60),
  next_sync_at          INTEGER NOT NULL DEFAULT 0
) STRICT;

CREATE INDEX IF NOT EXISTS nexus_source_schedules_due
  ON nexus_source_schedules(next_sync_at) WHERE next_sync_at > 0;

INSERT OR IGNORE INTO nexus_source_schedules (source_id, sync_interval_seconds, next_sync_at)
SELECT id, 900,
  CASE
    WHEN state = 'mirroring' AND last_sync_at > 0 THEN last_sync_at + 900
    ELSE 0
  END
FROM nexus_sources;
