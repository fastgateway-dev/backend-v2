package accesslog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/fastgateway-dev/backend-v2/internal/crypto"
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
//
// Seen is made from whole entries, hidden values included, so a cursor must
// never leave the server readable or be accepted unauthenticated: either would
// let someone test guesses of a hidden value. Seal and OpenCursor see to that.
type Cursor struct {
	Start int64 `json:"b"`
	// Last is the time of the oldest entry already returned, and Seen are the
	// entries with that time: several requests can share one.
	Last int64    `json:"t"`
	Seen []string `json:"s,omitempty"`
}

// cursorPrefix keeps a cursor apart from anything else encrypted with the key.
const cursorPrefix = "logs-cursor:"

// A cursor goes into a URL, where "+" would be read as a space.
var (
	urlSafe   = strings.NewReplacer("+", "-", "/", "_", "=", "")
	urlUnsafe = strings.NewReplacer("-", "+", "_", "/")
)

// Seal encrypts the cursor for a response.
func (c Cursor) Seal(encryptionKey string) (string, error) {
	b, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	sealed, err := crypto.Encrypt(cursorPrefix+string(b), encryptionKey)
	return urlSafe.Replace(sealed), err
}

// OpenCursor reads a cursor that Seal made.
func OpenCursor(s, encryptionKey string) (*Cursor, error) {
	s = urlUnsafe.Replace(s)
	s += strings.Repeat("=", (4-len(s)%4)%4)
	plain, err := crypto.Decrypt(s, encryptionKey)
	if err != nil {
		return nil, ErrInvalidCursor
	}
	b, ok := strings.CutPrefix(plain, cursorPrefix)
	if !ok {
		return nil, ErrInvalidCursor
	}
	var c Cursor
	if json.Unmarshal([]byte(b), &c) != nil || c.Start <= 0 || c.Last < c.Start ||
		c.Last-c.Start > int64(MaxRange) || len(c.Seen) > maxSeen {
		return nil, ErrInvalidCursor
	}
	return &c, nil
}

// Page is a page of entries, newest first. Next is nil on the last one.
type Page struct {
	Entries []Entry
	Next    *Cursor
	// Skipped is set when more entries shared one timestamp than can be told
	// apart between pages, so some may be missing.
	Skipped bool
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
			if round > 0 && errors.Is(err, ErrTimeout) {
				break // show what was found; the next page goes on from here
			}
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
					page.next(pos)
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
			page.Skipped = true
		}
		q.End = time.Unix(0, pos.Last+1)
	}
	page.next(pos)
	return page, nil
}

func (p *Page) next(c Cursor) {
	if len(c.Seen) > maxSeen {
		c.Last, c.Seen = c.Last-1, nil
		p.Skipped = true
	}
	if c.Last >= c.Start {
		p.Next = &c
	}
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
