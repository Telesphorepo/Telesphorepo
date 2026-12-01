// Package netrules holds the network rules of the server: named IP lists
// (presets that the server fetches and refreshes daily, and custom lists that admins edit), the
// client address behind trusted proxies, and the allowed networks of each repo (an address in
// them downloads from the repo). Request paths read in-memory snapshots; the database keeps the
// lists and the networks.
package netrules

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Telesphorepo/Telesphorepo/internal/audit"
	"github.com/Telesphorepo/Telesphorepo/internal/db"
	"github.com/Telesphorepo/Telesphorepo/internal/httpx"
	"github.com/Telesphorepo/Telesphorepo/internal/namesearch"
	"github.com/Telesphorepo/Telesphorepo/internal/netrules/dbq"
	"github.com/Telesphorepo/Telesphorepo/internal/repos"
	"github.com/Telesphorepo/Telesphorepo/internal/settings"
)

// List kinds.
const (
	KindPreset = "preset" // fetched from its source, read-only ranges
	KindCustom = "custom" // edited by admins
)

// Names of the preset lists, and "private", the built-in trusted_proxies entry.
const (
	PresetCloudflare    = "cloudflare"
	PresetGitHubActions = "github-actions"
	Private             = "private"
)

// privateRanges is the trusted_proxies entry "private": loopback, RFC 1918, unique local (ULA)
// and link-local addresses.
var privateRanges = []netip.Prefix{
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("::1/128"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("fe80::/10"),
}

const (
	refreshEvery = 24 * time.Hour
	checkEvery   = time.Hour
	fetchTimeout = 30 * time.Second
	maxBodyBytes = 8 << 20
	maxRanges    = 100000
	maxErrorLen  = 500

	maxCustomRanges = 10000
	maxTitleChars   = 100
	maxDescChars    = 1000
	loadPage        = 500

	// BaseURLEnv points every preset fetch at one test server: <base>/ips-v4, <base>/ips-v6
	// (cloudflare) and <base>/meta (github-actions). Only the e2e suite sets it.
	BaseURLEnv = "TR_E2E_PRESET_BASE_URL"
)

// preset is one fetched list.
type preset struct {
	name, title, description, source string
	fetch                            func(ctx context.Context, s *Service) ([]netip.Prefix, error)
}

var presets = []preset{
	{PresetCloudflare, "Cloudflare", "The addresses Cloudflare connects from when it proxies a site. Trust them as a reverse proxy when the server is behind Cloudflare.",
		"https://www.cloudflare.com/ips-v4, https://www.cloudflare.com/ips-v6", fetchCloudflare},
	{PresetGitHubActions, "GitHub Actions", "The addresses of GitHub-hosted Actions runners (the \"actions\" key of the GitHub meta API).",
		"https://api.github.com/meta", fetchGitHubActions},
}

// listState is the in-memory state of one list.
type listState struct {
	id          int64
	name, kind  string
	title, desc string
	source      string
	ranges      []netip.Prefix
	set         *ipSet // ranges compiled for lookup; storeList sets it
	fetchedAt   int64  // unix; 0: never (presets)
	err         string
	createdAt   int64
}

// List is an IP list as the admin API shows it. Ranges is left out of the list view.
type List struct {
	ID          int64      `json:"id"`
	Name        string     `json:"name"`
	Kind        string     `json:"kind"`
	Title       string     `json:"title"`
	Description string     `json:"description"`
	Count       int        `json:"count"`
	Ranges      *[]string  `json:"ranges,omitempty"` // only in the detail view
	Source      string     `json:"source"`
	FetchedAt   *time.Time `json:"fetched_at"`
	Error       string     `json:"error"`
	CreatedAt   time.Time  `json:"created_at"`
}

// Usage says what names a list: the allowed networks of repos (by repo name) and the trusted
// proxies (a row of trusted_proxy_lists, or an entry of TR_TRUSTED_PROXIES).
type Usage struct {
	Repos          []string `json:"repos"`
	TrustedProxies bool     `json:"trusted_proxies"`
}

func (u Usage) inUse() bool { return len(u.Repos) > 0 || u.TrustedProxies }

var (
	// ErrNotFound is a list name that does not exist.
	ErrNotFound = errors.New("IP list not found")
	// ErrExists is a list name that is taken.
	ErrExists = errors.New("an IP list with this name already exists")
	// ErrReadOnly is a change of a preset list.
	ErrReadOnly = errors.New("a preset list is fetched from its source and cannot be changed")
	// ErrNotPreset is a refresh of a custom list.
	ErrNotPreset = errors.New("only a preset list can be refreshed")
	// ErrEnvNamed is a rename of a list that TR_TRUSTED_PROXIES names.
	ErrEnvNamed = errors.New("the trusted proxies name this list in " + TrustedProxies.Def().Env() + "; change it there before the rename")
)

// InUseError refuses to delete a list that the allowed networks of a repo or trusted_proxies name.
type InUseError struct {
	Usage Usage
}

func (e *InUseError) Error() string {
	var parts []string
	for _, r := range e.Usage.Repos {
		parts = append(parts, "the allowed networks of "+r)
	}
	if e.Usage.TrustedProxies {
		parts = append(parts, "the trusted proxies")
	}
	return "the IP list is used by " + strings.Join(parts, ", ")
}

// Service keeps the IP lists, resolves client addresses and keeps the allowed networks of the
// repos.
type Service struct {
	rq, wq *dbq.Queries
	d      *db.DB
	set    settings.Provider
	audit  *audit.Log
	log    *slog.Logger
	client *http.Client
	base   string // BaseURLEnv; "" for the real sources

	lists     atomic.Pointer[map[string]*listState] // by name; copy on write under listsMu
	ids       atomic.Pointer[map[int64]*listState]  // the same lists by id
	listsMu   sync.Mutex
	refreshMu sync.Mutex // one fetch at a time
	trusted   atomic.Pointer[trustedSet]

	// trustedLists are the ids of the lists that trusted proxies include: the rows of
	// trusted_proxy_lists. envLists are the lists that TR_TRUSTED_PROXIES names, resolved once
	// at startup. A writer of trustedLists holds rulesMu.
	trustedLists atomic.Pointer[[]int64]
	envLists     []int64

	candMu sync.Mutex
	cands  map[netip.Addr]*Candidate // untrusted peers that sent forwarded headers

	// rulesMu guards rules. A writer of rules or of the trusted lists, and a rename or delete of a
	// list, holds it, so nothing names a list that is gone. Lock order: rulesMu, then listsMu.
	// reach is the index of rules by address, replaced under rulesMu whenever rules change.
	rulesMu sync.RWMutex
	rules   map[int64]*repoRules
	reach   atomic.Pointer[reachIndex]

	afterRules []func(ctx context.Context, repoID int64) // set before the server serves (AfterRulesChange)
}

// New returns the service. Load must run before it serves requests.
func New(d *db.DB, set settings.Provider, au *audit.Log, log *slog.Logger) *Service {
	if log == nil {
		log = slog.Default()
	}
	s := &Service{
		d: d, rq: dbq.New(d.R), wq: dbq.New(d.W), set: set, audit: au, log: log,
		client: &http.Client{
			Timeout: fetchTimeout,
			Transport: &http.Transport{
				Proxy:                 http.ProxyFromEnvironment,
				DialContext:           httpx.OutboundDialer(10*time.Second, 0).DialContext,
				TLSHandshakeTimeout:   10 * time.Second,
				ResponseHeaderTimeout: 20 * time.Second,
				MaxIdleConns:          2,
				IdleConnTimeout:       30 * time.Second,
			},
		},
		base:  strings.TrimRight(os.Getenv(BaseURLEnv), "/"),
		rules: map[int64]*repoRules{},
		cands: map[netip.Addr]*Candidate{},
	}
	empty := map[string]*listState{}
	s.lists.Store(&empty)
	noIDs := map[int64]*listState{}
	s.ids.Store(&noIDs)
	var none []int64
	s.trustedLists.Store(&none)
	return s
}

// Load creates the preset rows on the first start and reads every list and every repo's IP
// rules into memory.
func (s *Service) Load(ctx context.Context) error {
	now := time.Now().Unix()
	for _, p := range presets {
		err := s.d.Tx(ctx, func(tx *sql.Tx) error {
			q := dbq.New(tx)
			if err := q.EnsurePresetList(ctx, dbq.EnsurePresetListParams{Name: p.name, Title: p.title,
				Description: p.description, Source: p.source, CreatedAt: now}); err != nil {
				return err
			}
			r, err := q.GetIPListName(ctx, p.name)
			if err != nil {
				return err
			}
			return writeListGrams(ctx, q, r.ID, r.Name, r.Title)
		})
		if err != nil {
			return fmt.Errorf("create preset list %s: %w", p.name, err)
		}
	}
	m := map[string]*listState{}
	after := ""
	for {
		rows, err := s.rq.ListIPLists(ctx, dbq.ListIPListsParams{After: after, Limit: loadPage})
		if err != nil {
			return fmt.Errorf("load IP lists: %w", err)
		}
		for _, r := range rows {
			st, err := stateOf(r)
			if err != nil {
				return err
			}
			m[r.Name] = st
		}
		if len(rows) < loadPage {
			break
		}
		after = rows[len(rows)-1].Name
	}
	s.listsMu.Lock()
	s.storeList(func(all map[string]*listState) {
		for k, v := range m {
			all[k] = v
		}
	})
	s.listsMu.Unlock()
	if err := s.loadTrusted(ctx); err != nil {
		return err
	}
	return s.loadRules(ctx)
}

func stateOf(r dbq.IpList) (*listState, error) {
	var list []string
	if err := json.Unmarshal([]byte(r.Ranges), &list); err != nil {
		return nil, fmt.Errorf("load IP list %s: %w", r.Name, err)
	}
	st := &listState{id: r.ID, name: r.Name, kind: r.Kind, title: r.Title, desc: r.Description, source: r.Source,
		fetchedAt: r.FetchedAt, err: r.Error, createdAt: r.CreatedAt}
	for _, c := range list {
		if p, err := netip.ParsePrefix(c); err == nil {
			st.ranges = append(st.ranges, p)
		}
	}
	return st, nil
}

// RefreshStale refreshes the stale presets. A preset is stale when it was never fetched or its
// last good fetch is a day old. A failed fetch keeps the last good list and is logged.
func (s *Service) RefreshStale(ctx context.Context) error {
	now := time.Now().Unix()
	for _, p := range presets {
		st := (*s.lists.Load())[p.name]
		if st != nil && st.fetchedAt != 0 && now-st.fetchedAt < int64(refreshEvery/time.Second) {
			continue
		}
		if err := s.Refresh(ctx, p.name); err != nil && ctx.Err() == nil {
			s.log.Warn("refresh IP list; keeping the last good list", "list", p.name, "err", err.Error())
		}
	}
	return nil
}

func (st *listState) view(withRanges bool) List {
	l := List{ID: st.id, Name: st.name, Kind: st.kind, Title: st.title, Description: st.desc, Count: len(st.ranges),
		Source: st.source, Error: st.err, CreatedAt: time.Unix(st.createdAt, 0).UTC()}
	if st.fetchedAt != 0 {
		t := time.Unix(st.fetchedAt, 0).UTC()
		l.FetchedAt = &t
	}
	if withRanges {
		r := rangeStrings(st.ranges)
		l.Ranges = &r
	}
	return l
}

func rangeStrings(ps []netip.Prefix) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.String()
	}
	return out
}

// Lists returns every list without its ranges, presets first, then by name.
func (s *Service) Lists() []List {
	m := *s.lists.Load()
	out := make([]List, 0, len(m))
	for _, st := range m {
		out = append(out, st.view(false))
	}
	sortLists(out)
	return out
}

// Search returns the lists whose name or title holds text (folded, namesearch.Text), without
// their ranges, presets first, then by name: the rows of one gram of ip_list_grams (the gram that
// namesearch.Gram picks), each list then read from memory.
func (s *Service) Search(ctx context.Context, text string) ([]List, error) {
	g, ok, err := namesearch.Gram(ctx, text, func(ctx context.Context, g string, limit int64) (int64, error) {
		return s.rq.CountIPListGram(ctx, dbq.CountIPListGramParams{Gram: g, Limit: limit})
	})
	if err != nil || !ok {
		return []List{}, err
	}
	ids, err := s.rq.SearchIPLists(ctx, dbq.SearchIPListsParams{Gram: g, Text: text})
	if err != nil {
		return nil, err
	}
	out := make([]List, 0, len(ids))
	for _, id := range ids {
		if st := s.listByID(id); st != nil {
			out = append(out, st.view(false))
		}
	}
	sortLists(out)
	return out, nil
}

// writeListGrams writes the grams of the name and the title of list id (ip_list_grams) in the
// transaction of q, in place of the ones it had.
func writeListGrams(ctx context.Context, q *dbq.Queries, id int64, name, title string) error {
	if err := q.DeleteIPListGrams(ctx, id); err != nil {
		return err
	}
	text := namesearch.Fold(name) + "\x1f" + namesearch.Fold(title)
	grams := namesearch.Grams(name)
	for _, g := range namesearch.Grams(title) {
		if !slices.Contains(grams, g) {
			grams = append(grams, g)
		}
	}
	if len(grams) == 0 {
		return nil
	}
	js, err := json.Marshal(grams)
	if err != nil {
		return err
	}
	return q.InsertIPListGrams(ctx, dbq.InsertIPListGramsParams{ListID: id, Text: text, Grams: string(js)})
}

// sortLists sorts lists: presets first, then by name.
func sortLists(out []List) {
	slices.SortFunc(out, func(a, b List) int {
		if a.Kind != b.Kind {
			if a.Kind == KindPreset {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Name, b.Name)
	})
}

// Get returns list name with its ranges.
func (s *Service) Get(name string) (List, bool) {
	st := (*s.lists.Load())[name]
	if st == nil {
		return List{}, false
	}
	return st.view(true), true
}

// Exists reports whether list name exists.
func (s *Service) Exists(name string) bool { return (*s.lists.Load())[name] != nil }

// listByID returns list id (nil when it does not exist).
func (s *Service) listByID(id int64) *listState { return (*s.ids.Load())[id] }

// listSet returns the compiled ranges of list id (nil when it does not exist).
func (s *Service) listSet(id int64) *ipSet {
	if st := s.listByID(id); st != nil {
		return st.set
	}
	return nil
}

// storeList applies change to a copy of the snapshot and publishes it with its id index. Every
// state that change added compiles its ranges (a change stores a new state, never edits one).
// Caller holds listsMu.
func (s *Service) storeList(change func(m map[string]*listState)) {
	old := *s.lists.Load()
	m := make(map[string]*listState, len(old)+1)
	for k, v := range old {
		m[k] = v
	}
	change(m)
	ids := make(map[int64]*listState, len(m))
	for k, v := range m {
		if old[k] != v {
			v.set = newIPSet(v.ranges)
		}
		ids[v.id] = v
	}
	s.lists.Store(&m)
	s.ids.Store(&ids)
}

// Usage returns what names list name: the allowed networks of repos (through
// repo_networks_list_id) and the trusted proxies.
func (s *Service) Usage(ctx context.Context, name string) (Usage, error) {
	u, err := s.Usages(ctx, []string{name})
	return u[name], err
}

// Usages returns what names each list of names, by name, in one query for all of them (Usage).
// An unknown name has no usage.
func (s *Service) Usages(ctx context.Context, names []string) (map[string]Usage, error) {
	all := *s.lists.Load()
	ids := make([]int64, 0, len(names))
	for _, n := range names {
		if st := all[n]; st != nil {
			ids = append(ids, st.id)
		}
	}
	byID, err := s.usages(ctx, s.rq, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[string]Usage, len(names))
	for _, n := range names {
		if st := all[n]; st != nil {
			out[n] = byID[st.id]
		} else {
			out[n] = Usage{Repos: []string{}}
		}
	}
	return out, nil
}

func (s *Service) usage(ctx context.Context, q *dbq.Queries, id int64) (Usage, error) {
	u, err := s.usages(ctx, q, []int64{id})
	return u[id], err
}

// usages returns what names each list of ids, by id: the repos of all of them in one query.
func (s *Service) usages(ctx context.Context, q *dbq.Queries, ids []int64) (map[int64]Usage, error) {
	out := make(map[int64]Usage, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	js, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := q.ListReposOfLists(ctx, string(js))
	if err != nil {
		return nil, err
	}
	names := make(map[int64][]string, len(ids))
	for _, r := range rows {
		names[r.ListID.Int64] = append(names[r.ListID.Int64], r.Name)
	}
	for _, id := range ids {
		n := names[id]
		if n == nil {
			n = []string{}
		}
		slices.Sort(n)
		out[id] = Usage{Repos: n, TrustedProxies: s.trusts(id)}
	}
	return out, nil
}

// ListInput is a custom list as an admin writes it. A nil field keeps the current value on an
// update.
type ListInput struct {
	Name        *string   `json:"name"`
	Title       *string   `json:"title"`
	Description *string   `json:"description"`
	Ranges      *[]string `json:"ranges"`
}

// InvalidError is a list input that does not validate.
type InvalidError struct{ msg string }

func (e *InvalidError) Error() string { return e.msg }

func invalid(format string, args ...any) error { return &InvalidError{fmt.Sprintf(format, args...)} }

func checkText(field, v string, max int) (string, error) {
	v = strings.TrimSpace(v)
	if !utf8.ValidString(v) || utf8.RuneCountInString(v) > max {
		return "", invalid("%s must be at most %d characters", field, max)
	}
	for _, c := range v {
		if unicode.IsControl(c) && c != '\n' {
			return "", invalid("%s must not contain control characters", field)
		}
	}
	return v, nil
}

// parseCustomRanges validates the ranges of a custom list: CIDRs (masked) or addresses (a /32
// or /128), no duplicates.
func parseCustomRanges(in []string) ([]netip.Prefix, error) {
	if len(in) > maxCustomRanges {
		return nil, invalid("a list has at most %d ranges", maxCustomRanges)
	}
	out := make([]netip.Prefix, 0, len(in))
	seen := map[netip.Prefix]bool{}
	for _, raw := range in {
		v := strings.TrimSpace(raw)
		var p netip.Prefix
		if x, err := netip.ParsePrefix(v); err == nil {
			p = x.Masked()
		} else if a, err := netip.ParseAddr(v); err == nil {
			a = a.Unmap()
			p = netip.PrefixFrom(a, a.BitLen())
		} else {
			return nil, invalid("%q is not a CIDR or an address (e.g. 203.0.113.0/24)", clipText(v, 64))
		}
		if seen[p] {
			return nil, invalid("%s is listed twice", p)
		}
		seen[p] = true
		out = append(out, p)
	}
	return out, nil
}

func checkListName(name string) error {
	if !repos.NameRE.MatchString(name) {
		return invalid("the name must be 1 to 64 lower-case letters, digits, '.', '_' or '-', starting with a letter or digit")
	}
	return nil
}

// Create adds a custom list and records network.list.create.
func (s *Service) Create(ctx context.Context, in ListInput) (List, error) {
	var name, title, desc string
	var ranges []string
	if in.Name != nil {
		name = strings.TrimSpace(*in.Name)
	}
	if err := checkListName(name); err != nil {
		return List{}, err
	}
	if in.Title != nil {
		title = *in.Title
	}
	if in.Description != nil {
		desc = *in.Description
	}
	if in.Ranges != nil {
		ranges = *in.Ranges
	}
	title, err := checkText("title", title, maxTitleChars)
	if err != nil {
		return List{}, err
	}
	if title == "" {
		title = name
	}
	if desc, err = checkText("description", desc, maxDescChars); err != nil {
		return List{}, err
	}
	prefixes, err := parseCustomRanges(ranges)
	if err != nil {
		return List{}, err
	}
	js, _ := json.Marshal(rangeStrings(prefixes))

	s.listsMu.Lock()
	defer s.listsMu.Unlock()
	if s.Exists(name) {
		return List{}, ErrExists
	}
	now := time.Now().Unix()
	var id int64
	err = s.d.Tx(ctx, func(tx *sql.Tx) error {
		q := dbq.New(tx)
		var err error
		if id, err = q.CreateCustomList(ctx, dbq.CreateCustomListParams{Name: name, Title: title, Description: desc,
			Ranges: string(js), CreatedAt: now}); err != nil {
			return err
		}
		return writeListGrams(ctx, q, id, name, title)
	})
	if isUnique(err) {
		return List{}, ErrExists
	}
	if err != nil {
		return List{}, err
	}
	st := &listState{id: id, name: name, kind: KindCustom, title: title, desc: desc, ranges: prefixes, createdAt: now}
	s.storeList(func(m map[string]*listState) { m[name] = st })
	_ = s.audit.Record(ctx, audit.Event{Action: ActionListCreate, Target: name, Detail: map[string]any{"ranges": len(prefixes)}})
	return st.view(true), nil
}

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// Update changes custom list name: its name, title, description and ranges, and records
// network.list.update. Allowed networks and trusted proxies name the list by its id, so a rename
// changes one row. A list that TR_TRUSTED_PROXIES names keeps its name (ErrEnvNamed).
func (s *Service) Update(ctx context.Context, name string, in ListInput) (List, error) {
	s.rulesMu.Lock()
	defer s.rulesMu.Unlock()
	s.listsMu.Lock()
	defer s.listsMu.Unlock()
	cur := (*s.lists.Load())[name]
	if cur == nil {
		return List{}, ErrNotFound
	}
	if cur.kind != KindCustom {
		return List{}, ErrReadOnly
	}
	next := *cur
	var err error
	if in.Name != nil {
		next.name = strings.TrimSpace(*in.Name)
		if err := checkListName(next.name); err != nil {
			return List{}, err
		}
		if next.name != name && s.Exists(next.name) {
			return List{}, ErrExists
		}
		if next.name != name && slices.Contains(s.envLists, cur.id) {
			return List{}, ErrEnvNamed
		}
	}
	if in.Title != nil {
		if next.title, err = checkText("title", *in.Title, maxTitleChars); err != nil {
			return List{}, err
		}
		if next.title == "" {
			next.title = next.name
		}
	}
	if in.Description != nil {
		if next.desc, err = checkText("description", *in.Description, maxDescChars); err != nil {
			return List{}, err
		}
	}
	if in.Ranges != nil {
		if next.ranges, err = parseCustomRanges(*in.Ranges); err != nil {
			return List{}, err
		}
	}
	js, _ := json.Marshal(rangeStrings(next.ranges))
	err = s.d.Tx(ctx, func(tx *sql.Tx) error {
		q := dbq.New(tx)
		if err := q.UpdateCustomList(ctx, dbq.UpdateCustomListParams{Name: next.name, Title: next.title,
			Description: next.desc, Ranges: string(js), ID: cur.id}); err != nil {
			return err
		}
		if next.name != cur.name || next.title != cur.title {
			if err := writeListGrams(ctx, q, cur.id, next.name, next.title); err != nil {
				return err
			}
		}
		detail := map[string]any{"ranges": len(next.ranges)}
		if next.name != name {
			detail["renamed_from"] = name
		}
		return s.audit.RecordTx(ctx, tx, audit.Event{Action: ActionListUpdate, Target: next.name, Detail: detail})
	})
	if isUnique(err) {
		return List{}, ErrExists
	}
	if err != nil {
		return List{}, err
	}
	s.storeList(func(m map[string]*listState) {
		delete(m, name)
		m[next.name] = &next
	})
	return next.view(true), nil
}

// Delete removes custom list name. A list that allowed networks or the trusted proxies name is
// refused with an *InUseError. It records network.list.delete.
func (s *Service) Delete(ctx context.Context, name string) error {
	s.rulesMu.Lock()
	defer s.rulesMu.Unlock()
	s.listsMu.Lock()
	defer s.listsMu.Unlock()
	cur := (*s.lists.Load())[name]
	if cur == nil {
		return ErrNotFound
	}
	if cur.kind != KindCustom {
		return ErrReadOnly
	}
	err := s.d.Tx(ctx, func(tx *sql.Tx) error {
		q := dbq.New(tx)
		u, err := s.usage(ctx, q, cur.id)
		if err != nil {
			return err
		}
		if u.inUse() {
			return &InUseError{Usage: u}
		}
		if err := q.DeleteCustomList(ctx, cur.id); err != nil {
			return err
		}
		return s.audit.RecordTx(ctx, tx, audit.Event{Action: ActionListDelete, Target: name})
	})
	if err != nil {
		return err
	}
	s.storeList(func(m map[string]*listState) { delete(m, name) })
	return nil
}

// Refresh fetches preset name now. A failed fetch keeps the last good list and records the
// error, which Refresh also returns. ErrNotFound for an unknown name, ErrNotPreset for a custom
// list.
func (s *Service) Refresh(ctx context.Context, name string) error {
	i := slices.IndexFunc(presets, func(p preset) bool { return p.name == name })
	if i < 0 {
		if s.Exists(name) {
			return ErrNotPreset
		}
		return ErrNotFound
	}
	p := presets[i]
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()

	ranges, err := p.fetch(ctx, s)
	if err == nil && len(ranges) == 0 {
		err = errors.New("the list has no ranges")
	}
	s.listsMu.Lock()
	defer s.listsMu.Unlock()
	cur := (*s.lists.Load())[name]
	if cur == nil {
		return ErrNotFound
	}
	next := *cur
	if err != nil {
		next.err = clipText(err.Error(), maxErrorLen)
		if werr := s.wq.SetPresetError(context.WithoutCancel(ctx), dbq.SetPresetErrorParams{Name: name, Error: next.err}); werr != nil {
			s.log.Error("record IP list error", "list", name, "err", werr.Error())
		}
		s.storeList(func(m map[string]*listState) { m[name] = &next })
		return err
	}
	js, _ := json.Marshal(rangeStrings(ranges))
	now := time.Now().Unix()
	if err := s.wq.SavePresetRanges(context.WithoutCancel(ctx), dbq.SavePresetRangesParams{Name: name, Ranges: string(js), FetchedAt: now}); err != nil {
		return fmt.Errorf("save IP list %s: %w", name, err)
	}
	next.ranges, next.fetchedAt, next.err = ranges, now, ""
	s.storeList(func(m map[string]*listState) { m[name] = &next })
	return nil
}

// get fetches url and returns at most maxBodyBytes of a 200 answer.
func (s *Service) get(ctx context.Context, url string, header map[string]string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "telesphorepo")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: status %d", url, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", url, err)
	}
	if len(b) > maxBodyBytes {
		return nil, fmt.Errorf("GET %s: the answer is larger than %d bytes", url, maxBodyBytes)
	}
	return b, nil
}

// parseRanges parses CIDRs, one per item, and refuses the whole list when one does not parse.
func parseRanges(items []string, from string) ([]netip.Prefix, error) {
	if len(items) > maxRanges {
		return nil, fmt.Errorf("%s: more than %d ranges", from, maxRanges)
	}
	out := make([]netip.Prefix, 0, len(items))
	for _, it := range items {
		p, err := netip.ParsePrefix(strings.TrimSpace(it))
		if err != nil {
			return nil, fmt.Errorf("%s: %q is not a CIDR", from, clipText(it, 64))
		}
		out = append(out, p.Masked())
	}
	return out, nil
}

func clipText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// fetchCloudflare reads https://www.cloudflare.com/ips-v4 and /ips-v6: one CIDR per line.
func fetchCloudflare(ctx context.Context, s *Service) ([]netip.Prefix, error) {
	base := "https://www.cloudflare.com"
	if s.base != "" {
		base = s.base
	}
	var all []netip.Prefix
	for _, p := range []string{"/ips-v4", "/ips-v6"} {
		b, err := s.get(ctx, base+p, nil)
		if err != nil {
			return nil, err
		}
		var lines []string
		sc := bufio.NewScanner(strings.NewReader(string(b)))
		for sc.Scan() {
			if l := strings.TrimSpace(sc.Text()); l != "" {
				lines = append(lines, l)
			}
		}
		if err := sc.Err(); err != nil {
			return nil, fmt.Errorf("%s: %w", base+p, err)
		}
		r, err := parseRanges(lines, base+p)
		if err != nil {
			return nil, err
		}
		all = append(all, r...)
	}
	return all, nil
}

// fetchGitHubActions reads the "actions" key of https://api.github.com/meta.
func fetchGitHubActions(ctx context.Context, s *Service) ([]netip.Prefix, error) {
	base := "https://api.github.com"
	if s.base != "" {
		base = s.base
	}
	url := base + "/meta"
	b, err := s.get(ctx, url, map[string]string{"Accept": "application/vnd.github+json"})
	if err != nil {
		return nil, err
	}
	var meta struct {
		Actions []string `json:"actions"`
	}
	if err := json.Unmarshal(b, &meta); err != nil {
		return nil, fmt.Errorf("%s: not the expected JSON: %w", url, err)
	}
	return parseRanges(meta.Actions, url)
}
