package accesslog

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"time"
)

const (
	// PageSize is how many entries one page has at most.
	PageSize = 100
	// MaxRange is the longest time one search may cover.
	MaxRange = 7 * 24 * time.Hour
	// maxRounds bounds the queries for one page when many entries are dropped.
	maxRounds = 5
	// maxSeen bounds the cursor when many requests share one timestamp.
	maxSeen = 200
)

// ErrInvalidCursor is returned for a cursor this package didn't make.
var ErrInvalidCursor = errors.New("invalid cursor")

// Cursor continues a search at older entries. It keeps the start of the
// search, so that "last 15 minutes" doesn't move between pages.
type Cursor struct {
	Start int64 `json:"b"`
	// Last is the time of the oldest entry already returned, and Seen are the
	// entries with that time: several requests can share one.
	Last int64    `json:"t"`
	Seen []string `json:"s,omitempty"`
}

func (c Cursor) String() string {
	b, _ := json.Marshal(c) //nolint:errcheck // plain numbers and strings
	return base64.RawURLEncoding.EncodeToString(b)
}

// ParseCursor reads a cursor from a request.
func ParseCursor(s string) (*Cursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil, ErrInvalidCursor
	}
	var c Cursor
	if json.Unmarshal(b, &c) != nil || c.Start <= 0 || c.Last < c.Start ||
		c.Last-c.Start > int64(MaxRange) || len(c.Seen) > maxSeen {
		return nil, ErrInvalidCursor
	}
	return &c, nil
}

// Page is a page of entries, newest first. Next is empty on the last one.
type Page struct {
	Entries []Entry
	Next    string
}

// Fetcher is what Read needs of a Client.
type Fetcher interface {
	Fetch(ctx context.Context, q Query) ([]Record, error)
}

// Read returns a page of the requests in the query's scope. With a cursor it
// continues there and ignores the query's times.
func Read(ctx context.Context, src Fetcher, q Query, cur *Cursor) (Page, error) {
	page := Page{Entries: []Entry{}}
	pos := Cursor{Start: q.Start.UnixNano()}
	if cur != nil {
		pos = *cur
		q.Start = time.Unix(0, pos.Start)
		q.End = time.Unix(0, pos.Last+1) // End is exclusive
	}
	for round := 0; round < maxRounds; round++ {
		if !q.End.After(q.Start) {
			return page, nil
		}
		q.Limit = PageSize + len(pos.Seen)
		records, err := src.Fetch(ctx, q)
		if err != nil {
			return Page{}, err
		}
		fresh := false
		for i, r := range records {
			key, ns := r.key(), r.Time.UnixNano()
			if ns == pos.Last && contains(pos.Seen, key) {
				continue
			}
			fresh = true
			if ns != pos.Last {
				pos.Last, pos.Seen = ns, nil
			}
			pos.Seen = append(pos.Seen, key)
			route, client, ok := q.Scope.match(r.Fields)
			if !ok || !q.matchFilters(r.Fields) {
				continue
			}
			page.Entries = append(page.Entries, r.entry(route, client, q.Reveal))
			if len(page.Entries) == PageSize {
				if i < len(records)-1 || len(records) >= q.Limit {
					page.Next = pos.next()
				}
				return page, nil
			}
		}
		if len(records) < q.Limit {
			return page, nil
		}
		if !fresh || len(pos.Seen) > maxSeen {
			// Only entries with one timestamp, more than a page can tell
			// apart. Go past it rather than stop here for good.
			pos.Last, pos.Seen = pos.Last-1, nil
		}
		q.End = time.Unix(0, pos.Last+1)
	}
	page.Next = pos.next()
	return page, nil
}

func (c Cursor) next() string {
	if len(c.Seen) > maxSeen {
		c.Last, c.Seen = c.Last-1, nil
	}
	if c.Last < c.Start {
		return ""
	}
	return c.String()
}

// key identifies a record among those with the same time.
func (r Record) key() string {
	names := make([]string, 0, len(r.Fields))
	for name := range r.Fields {
		names = append(names, name)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, name := range names {
		h.Write([]byte(name + "\x00" + r.Fields[name] + "\x00"))
	}
	return hex.EncodeToString(h.Sum(nil)[:6])
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func regexpQuote(s string) string { return regexp.QuoteMeta(s) }
