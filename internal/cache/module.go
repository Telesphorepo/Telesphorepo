// Package cache is the cache module: the settings group cache on Settings > General (the times of
// the Cache-Control header of public files, internal/cachecontrol) and the repo field cache that
// replaces them for one repo. The server's wiring builds the header's policy from both
// (route.Mux.SetCachePolicy).
package cache

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/Telesphorepo/Telesphorepo/internal/cache/dbq"
	"github.com/Telesphorepo/Telesphorepo/internal/cachecontrol"
	"github.com/Telesphorepo/Telesphorepo/internal/module"
	"github.com/Telesphorepo/Telesphorepo/internal/perm"
	"github.com/Telesphorepo/Telesphorepo/internal/repos"
	"github.com/Telesphorepo/Telesphorepo/internal/settings"
)

// Module returns the cache module.
func Module() module.Module {
	m := &mod{}
	return module.Module{
		ID: "cache", Title: "Download caching",
		Register: func(x *module.Extender) {
			x.Schema(component())
			x.Settings(&settings.Group{ID: "cache", Label: "Download caching", Perm: perm.SettingsGeneral, Defs: cachecontrol.Defs()})
			x.Init(func(ctx context.Context, h *module.Host) error {
				if err := m.load(ctx, dbq.New(h.DB.R)); err != nil {
					return err
				}
				h.Repos.OnDelete(m.forget) // the row cascades with the repo; an id can be used again
				return nil
			})
			x.RepoField(m.field())
		},
	}
}

// mod holds the override of each repo that has one, in memory for the request path.
type mod struct {
	mu   sync.RWMutex
	byID map[int64]json.RawMessage // repo id -> the stored form (cachecontrol.Normalize)
}

// loadPage is how many rows one page of the startup load reads.
const loadPage = 500

func (m *mod) load(ctx context.Context, q *dbq.Queries) error {
	byID := map[int64]json.RawMessage{}
	var after int64
	for {
		rows, err := q.ListRepoCache(ctx, dbq.ListRepoCacheParams{After: after, Limit: loadPage})
		if err != nil {
			return fmt.Errorf("load the cache times of the repos: %w", err)
		}
		for _, r := range rows {
			if v := overrideOf(r).JSON(); v != nil {
				byID[r.RepoID] = v
			}
		}
		if len(rows) < loadPage {
			break
		}
		after = rows[len(rows)-1].RepoID
	}
	m.mu.Lock()
	m.byID = byID
	m.mu.Unlock()
	return nil
}

// field is the repo field cache of every repo: the times of its Cache-Control header that replace
// the server's settings, {"fresh", "stale", "fixed"}, each optional. A value that sets none
// removes the override. Editing the repo's settings is enough: the times change only its own
// answers.
func (m *mod) field() repos.Field {
	return repos.Field{
		Name:    cachecontrol.Field,
		Applies: func(string, string) bool { return true },
		// nil (no override) equals the value of a repo without one, so it changes nothing there.
		Validate: func(_ context.Context, _ *repos.Repo, raw json.RawMessage) (json.RawMessage, error) {
			return cachecontrol.Normalize(raw)
		},
		Save: func(ctx context.Context, tx *sql.Tx, repo *repos.Repo, v json.RawMessage) error {
			q := dbq.New(tx)
			o := cachecontrol.Parse(v)
			if o.Empty() {
				return q.DeleteRepoCache(ctx, repo.ID)
			}
			return q.SetRepoCache(ctx, dbq.SetRepoCacheParams{RepoID: repo.ID, Fresh: seconds(o.Fresh), Stale: seconds(o.Stale), Fixed: seconds(o.Fixed)})
		},
		Committed: func(repoID int64, v json.RawMessage) {
			m.mu.Lock()
			defer m.mu.Unlock()
			if len(v) == 0 {
				delete(m.byID, repoID)
			} else {
				m.byID[repoID] = v
			}
		},
		Load: func(repoID int64) json.RawMessage {
			m.mu.RLock()
			defer m.mu.RUnlock()
			return m.byID[repoID]
		},
	}
}

// forget drops the override of a deleted repo.
func (m *mod) forget(repoID int64) {
	m.mu.Lock()
	delete(m.byID, repoID)
	m.mu.Unlock()
}

func seconds(d *time.Duration) sql.NullInt64 {
	if d == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: cachecontrol.Seconds(*d), Valid: true}
}

func overrideOf(r dbq.RepoCache) cachecontrol.Override {
	dur := func(n sql.NullInt64) *time.Duration {
		if !n.Valid {
			return nil
		}
		d := time.Duration(n.Int64) * time.Second
		return &d
	}
	return cachecontrol.Override{Fresh: dur(r.Fresh), Stale: dur(r.Stale), Fixed: dur(r.Fixed)}
}
