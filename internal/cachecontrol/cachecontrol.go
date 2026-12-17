// Package cachecontrol is the Cache-Control header of the stored files of public repos: the
// server's times (the settings cache.*), a repo's override of them (the repo field cache), and the
// policy that the route step puts in the context of a public format read for
// assets.Reader.ServeAsset. The edge module writes the same times into config.json and the repo
// objects, so the Worker sends the same header. It imports nothing of the request path (format,
// assets, route, the module framework), so route and assets can import it.
package cachecontrol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/Telesphorepo/Telesphorepo/internal/settings"
)

// The settings of the group cache (Settings > General), read live per request. The module cache
// registers the group.
var (
	Fresh = settings.Duration(&settings.Def{Key: "cache.fresh", Default: "30s", Zero: true, Label: "Changing files stay fresh for",
		Help:     "Browsers, proxies and edge delivery reuse their copy of a public file that can change, such as maven-metadata.xml or a raw file that uploads replace, this long without asking the server. 0 asks every time.",
		Validate: wholeSeconds})
	Stale = settings.Duration(&settings.Def{Key: "cache.stale", Default: "24h", Zero: true, Label: "Then serve the old copy for",
		Help:     "After that, the old copy of a changing file still answers this long while a new one is fetched in the background, so a file that few people read is never slow. 0 waits for the new one.",
		Validate: wholeSeconds})
	Fixed = settings.Duration(&settings.Def{Key: "cache.fixed", Default: "24h", Zero: true, Label: "Files that never change stay fresh for",
		Help:     "Browsers, proxies and edge delivery reuse their copy of a public file that no upload can replace, such as a release, this long. A file deleted and uploaded again can differ, so this is how long a copy can be wrong. 0 asks every time.",
		Validate: wholeSeconds})
)

// Defs returns the definitions of the group cache.
func Defs() []*settings.Def { return []*settings.Def{Fresh.Def(), Stale.Def(), Fixed.Def()} }

// wholeSeconds refuses a duration that is not a whole number of seconds: the header and the edge
// objects count seconds.
func wholeSeconds(v any) error {
	if v.(time.Duration)%time.Second != 0 {
		return errors.New("must be a whole number of seconds")
	}
	return nil
}

// Field is the repo field that overrides the times of one repo: {"fresh", "stale", "fixed"},
// each a duration and optional.
const Field = "cache"

// Times are the three times of a policy: Fresh and Stale for a path that can change, Fixed for an
// immutable one.
type Times struct {
	Fresh, Stale, Fixed time.Duration
}

// Server returns the server's times in s.
func Server(s *settings.Snapshot) Times {
	return Times{Fresh: Fresh.Get(s), Stale: Stale.Get(s), Fixed: Fixed.Get(s)}
}

// Override is the value of the repo field cache: each time it sets replaces the server's.
type Override struct {
	Fresh, Stale, Fixed *time.Duration
}

// Empty reports whether o sets no time.
func (o Override) Empty() bool { return o.Fresh == nil && o.Stale == nil && o.Fixed == nil }

// Over returns t with the times that o sets in place of its own.
func (o Override) Over(t Times) Times {
	for _, p := range []struct {
		set *time.Duration
		to  *time.Duration
	}{{o.Fresh, &t.Fresh}, {o.Stale, &t.Stale}, {o.Fixed, &t.Fixed}} {
		if p.set != nil {
			*p.to = *p.set
		}
	}
	return t
}

// overrideJSON is the JSON of an Override: the canonical text of each time it sets.
type overrideJSON struct {
	Fresh *string `json:"fresh,omitempty"`
	Stale *string `json:"stale,omitempty"`
	Fixed *string `json:"fixed,omitempty"`
}

// Normalize checks a value of the repo field and returns its stored form: the times it sets as
// canonical text ("30s", "24h"). A time is a duration of whole seconds, 0 or more, in any form the
// duration settings take ("90 days"). An object that sets no time (or null) returns nil: the repo
// has no override.
func Normalize(raw json.RawMessage) (json.RawMessage, error) {
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return nil, nil
	}
	var in overrideJSON
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return nil, errors.New(`must be an object {"fresh", "stale", "fixed"} of durations such as "30s" or "24h", each optional`)
	}
	var o Override
	for _, p := range []struct {
		name string
		text *string
		to   **time.Duration
	}{{"fresh", in.Fresh, &o.Fresh}, {"stale", in.Stale, &o.Stale}, {"fixed", in.Fixed, &o.Fixed}} {
		if p.text == nil {
			continue
		}
		d, err := settings.ParseDuration(*p.text)
		if err != nil || d < 0 {
			return nil, fmt.Errorf("%s: %q is not a duration such as \"30s\", \"10m\" or \"24h\"", p.name, *p.text)
		}
		if err := wholeSeconds(d); err != nil {
			return nil, fmt.Errorf("%s %s", p.name, err)
		}
		*p.to = &d
	}
	return o.JSON(), nil
}

// JSON returns the stored form of o; nil when it sets no time.
func (o Override) JSON() json.RawMessage {
	if o.Empty() {
		return nil
	}
	text := func(d *time.Duration) *string {
		if d == nil {
			return nil
		}
		s := settings.CanonicalDuration(*d)
		return &s
	}
	b, _ := json.Marshal(overrideJSON{Fresh: text(o.Fresh), Stale: text(o.Stale), Fixed: text(o.Fixed)})
	return b
}

// Parse returns the override of a stored value of the repo field (Normalize's form); none for
// nil or a value that does not parse.
func Parse(raw json.RawMessage) Override {
	var in overrideJSON
	if len(raw) == 0 || json.Unmarshal(raw, &in) != nil {
		return Override{}
	}
	var o Override
	for _, p := range []struct {
		text *string
		to   **time.Duration
	}{{in.Fresh, &o.Fresh}, {in.Stale, &o.Stale}, {in.Fixed, &o.Fixed}} {
		if p.text == nil {
			continue
		}
		if d, err := settings.ParseDuration(*p.text); err == nil && d >= 0 {
			*p.to = &d
		}
	}
	return o
}

// Policy is the header of the stored files of one public repo: its times and the class of its
// paths.
type Policy struct {
	Times
	// Immutable reports whether an asset path can never change (the format's EdgeSpec class, the
	// one the edge uses); nil: every path can change.
	Immutable func(path string) bool
}

// For returns the policy of a public repo: the server's times in s, the repo's override (the
// value of its field cache, nil for none) over them, and the class of its paths.
func For(s *settings.Snapshot, field json.RawMessage, immutable func(path string) bool) Policy {
	return Policy{Times: Parse(field).Over(Server(s)), Immutable: immutable}
}

// Seconds is d in whole seconds, as the header and the edge objects carry it.
func Seconds(d time.Duration) int64 { return int64(d / time.Second) }

// Header returns the Cache-Control of the stored file at path. An immutable path is fresh for
// Fixed; a path that can change is fresh for Fresh, then served stale for Stale while a cache
// fetches it again. A time of 0 asks every time (no-cache). It never says immutable: a path that
// a replace cannot change can still be deleted and uploaded again, and a copy in a browser or
// another cache cannot be purged, so Fixed bounds how long such a copy can be wrong.
func (p Policy) Header(path string) string {
	if p.Immutable != nil && p.Immutable(path) {
		if x := Seconds(p.Fixed); x > 0 {
			return "public, max-age=" + strconv.FormatInt(x, 10)
		}
		return "public, no-cache"
	}
	fresh, stale := Seconds(p.Fresh), Seconds(p.Stale)
	switch {
	case fresh == 0 && stale == 0:
		return "public, no-cache"
	case stale == 0:
		return "public, max-age=" + strconv.FormatInt(fresh, 10)
	}
	return "public, max-age=" + strconv.FormatInt(fresh, 10) + ", stale-while-revalidate=" + strconv.FormatInt(stale, 10)
}

type policyKey struct{}

// WithPolicy returns ctx with the policy of the public repo that a format read reads.
func WithPolicy(ctx context.Context, p Policy) context.Context {
	return context.WithValue(ctx, policyKey{}, p)
}

// FromContext returns the policy of the request's repo; ok=false for a read that gets no header
// from it (a repo that not everyone reads gets Cache-Control: private instead).
func FromContext(ctx context.Context) (Policy, bool) {
	p, ok := ctx.Value(policyKey{}).(Policy)
	return p, ok
}
