// Package seed makes deterministic synthetic data for performance tests.
//
// A Plan names a size, a seed, the number of owners and teams, and how
// unevenly records fall among them. Every value the plan gives (an owner, a
// team, a time, a piece of text, a random stream) depends on the plan and
// the record's index alone, never on the clock, the order of calls or the
// machine, so the same plan builds the same dataset everywhere and Checksum
// proves it.
//
// An app seeds up to StoreLimit records through its own store with ViaStore,
// so the data passes the same checks as real data. Above that it writes rows
// with Bulk, and Verify reads a sample back through the store to show the
// bulk rows are ones the app accepts.
//
// Owners are person1@example.org to personN@example.org, and text is drawn
// from a fixed list of ordinary words, so a dataset never holds anything
// that looks like a real person, address or number.
package seed

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// StoreLimit is the largest plan ViaStore seeds. Above it, use Bulk.
const StoreLimit = 10000

// MaxSize is the largest plan Validate accepts.
const MaxSize = 10000000

// bulkBatch is the number of rows Bulk writes in each transaction.
const bulkBatch = 5000

// Base is the time of record 0. Record i is Base plus i seconds.
var Base = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// Plan describes a dataset.
type Plan struct {
	// Size is the number of records, from 1 to MaxSize.
	Size int
	// Seed selects the dataset; the same seed gives the same data.
	Seed uint64
	// Owners is the number of people who own records, at least 1.
	Owners int
	// Teams is the number of teams, at least 1. 1 means no teams.
	Teams int
	// Tenants is Teams under its old name. The larger of the two counts.
	//
	// Deprecated: use Teams. Removed in v0.30.0.
	Tenants int
	// Skew is the Zipf exponent from 0 to 3: owner (or team) n holds a
	// share proportional to 1/n^Skew, so owner 1 holds the most. 0 is
	// uniform.
	Skew float64
}

// DefaultPlan is the plan make seed and make perf use for a size: seed 1,
// fifty owners, one team, and a skew of 1.1, under which the first owner
// holds about a quarter of the records, as the most active person in a
// small organisation does.
func DefaultPlan(size int) Plan {
	return Plan{Size: size, Seed: 1, Owners: 50, Teams: 1, Skew: 1.1}
}

// Validate reports a plan that cannot be built.
func (p Plan) Validate() error {
	switch {
	case p.Size < 1 || p.Size > MaxSize:
		return fmt.Errorf("seed: the size %d is outside 1 to %d", p.Size, MaxSize)
	case p.Owners < 1:
		return errors.New("seed: a plan needs at least one owner")
	case p.teamCount() < 1:
		return errors.New("seed: a plan needs at least one team")
	case !(p.Skew >= 0 && p.Skew <= 3):
		return fmt.Errorf("seed: the skew %v is outside 0 to 3", p.Skew)
	}
	return nil
}

var sizeRe = regexp.MustCompile(`^([1-9][0-9]*)([kKmM]?)$`)

// ParseSize reads a dataset size: 100, 10k, 100k, 1m, or a plain number of
// records from 1 to MaxSize. Case is ignored.
func ParseSize(s string) (int, error) {
	m := sizeRe.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("seed: %q is not a dataset size such as 100, 10k, 100k or 1m", s)
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, fmt.Errorf("seed: %q is not a dataset size", s)
	}
	switch strings.ToLower(m[2]) {
	case "k":
		n *= 1000
	case "m":
		n *= 1000000
	}
	if n < 1 || n > MaxSize {
		return 0, fmt.Errorf("seed: %q is outside 1 to %d records", s, MaxSize)
	}
	return n, nil
}

func fnv64a(s string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(s))
	return h.Sum64()
}

// Stream is a random source named for its use. The same plan and name give
// the same sequence on any machine: PCG(Seed, fnv64a(name)).
func (p Plan) Stream(name string) *rand.Rand {
	return rand.New(rand.NewPCG(p.Seed, fnv64a(name)))
}

// at is the random source for one record and one use, so that a record's
// values do not depend on the order in which records are asked for.
func (p Plan) at(key string, i int) *rand.Rand {
	return rand.New(rand.NewPCG(p.Seed^fnv64a(key), uint64(i)))
}

// zipf holds cumulative weights for n ranks at an exponent, shared between
// calls.
var zipfs sync.Map // zipfKey -> []float64

type zipfKey struct {
	n    int
	skew float64
}

func cumulative(n int, skew float64) []float64 {
	k := zipfKey{n, skew}
	if c, ok := zipfs.Load(k); ok {
		return c.([]float64)
	}
	c := make([]float64, n)
	total := 0.0
	for r := 1; r <= n; r++ {
		total += 1 / math.Pow(float64(r), skew)
		c[r-1] = total
	}
	for r := range c {
		c[r] /= total
	}
	zipfs.Store(k, c)
	return c
}

// rank draws a rank from 1 to n for record i.
func (p Plan) rank(key string, i, n int) int {
	if n <= 1 {
		return 1
	}
	u := p.at(key, i).Float64()
	c := cumulative(n, p.Skew)
	r := sort.SearchFloat64s(c, u)
	if r >= n {
		r = n - 1
	}
	return r + 1
}

// Owner is the owner of record i: person{n}@example.org, with n from 1 to
// Owners, person1 the most frequent.
func (p Plan) Owner(i int) string {
	return "person" + strconv.Itoa(p.rank("owner", i, p.Owners)) + "@example.org"
}

// Team is the team of record i, from 1 to Teams, team 1 the most
// frequent.
// The draw is named "tenant", as it was before the rename, so that a seed gives the same data.
func (p Plan) Team(i int) int { return p.rank("tenant", i, p.teamCount()) }

// teamCount is the number of teams: Teams, or the deprecated Tenants when
// that is larger.
func (p Plan) teamCount() int { return max(p.Teams, p.Tenants) }

// Time is the time of record i: Base plus i seconds.
func (p Plan) Time(i int) time.Time { return Base.Add(time.Duration(i) * time.Second) }

// words are ordinary words with no digits or names, so text never looks
// like a person, an address or a number.
var words = strings.Fields(`
	anchor batten beacon berth bilge bosun breeze buoy cabin canvas chart
	cleat compass current deck dinghy dock drift ebb fender ferry fleet flood
	galley gust halyard harbour hatch helm hull jetty keel knot ladder launch
	ledger lee line locker mast mooring net oar paddle pier pontoon quay rail
	reef rigging rope rudder sail shackle sheet shore slip spar stern swell
	tack tide tiller trim wake winch wind yard tender sound channel point
	notes roster booking repair season paint varnish check review meeting
	morning evening weekend course race crew guest member visitor safety
`)

// maxText is the longest text Text returns, in bytes.
const maxText = 2000

// Text is words of text for record i, at most 2000 bytes. Up to that
// length it has exactly the number of words asked for.
func (p Plan) Text(i int, n int) string {
	if n < 1 {
		n = 1
	}
	r := p.at("text", i)
	var b strings.Builder
	for k := 0; k < n; k++ {
		w := words[r.IntN(len(words))]
		if b.Len()+1+len(w) > maxText {
			break
		}
		if k > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(w)
	}
	return b.String()
}

// ViaStore calls add for each record from 0 to Size-1 in order, so that the
// app seeds through its own store. It refuses a plan over StoreLimit before
// calling add, and stops at the first error, which it returns with the
// record's index.
func ViaStore(ctx context.Context, p Plan, add func(ctx context.Context, i int) error) error {
	if err := p.Validate(); err != nil {
		return err
	}
	if p.Size > StoreLimit {
		return fmt.Errorf("seed: %d records is over the store limit of %d; use Bulk", p.Size, StoreLimit)
	}
	for i := 0; i < p.Size; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := add(ctx, i); err != nil {
			return fmt.Errorf("seed: record %d: %w", i, err)
		}
	}
	return nil
}

var ident = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

func checkIdent(kind, s string) error {
	if !ident.MatchString(s) {
		return fmt.Errorf("seed: %q is not a %s name of lower-case letters, digits and underscores", s, kind)
	}
	return nil
}

// Bulk writes Size rows into table, row(i) giving the values for cols in
// order. It writes 5000 rows in each transaction. An error rolls back the
// batch it happened in and is returned; earlier batches stay, and the
// caller treats the dataset as failed.
func Bulk(ctx context.Context, db *sql.DB, p Plan, table string, cols []string, row func(i int) []any) error {
	if err := p.Validate(); err != nil {
		return err
	}
	if err := checkIdent("table", table); err != nil {
		return err
	}
	if len(cols) == 0 {
		return errors.New("seed: Bulk needs at least one column")
	}
	for _, c := range cols {
		if err := checkIdent("column", c); err != nil {
			return err
		}
	}
	q := "INSERT INTO " + table + " (" + strings.Join(cols, ", ") + ") VALUES (" +
		strings.TrimSuffix(strings.Repeat("?, ", len(cols)), ", ") + ")"
	for start := 0; start < p.Size; start += bulkBatch {
		end := min(start+bulkBatch, p.Size)
		if err := bulkBatchRun(ctx, db, q, len(cols), start, end, row); err != nil {
			return err
		}
	}
	return nil
}

func bulkBatchRun(ctx context.Context, db *sql.DB, q string, ncols, start, end int, row func(int) []any) (err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			tx.Rollback()
		}
	}()
	st, err := tx.PrepareContext(ctx, q)
	if err != nil {
		return err
	}
	defer st.Close()
	for i := start; i < end; i++ {
		v := row(i)
		if len(v) != ncols {
			return fmt.Errorf("seed: row %d has %d values for %d columns", i, len(v), ncols)
		}
		if _, err := st.ExecContext(ctx, v...); err != nil {
			return fmt.Errorf("seed: row %d: %w", i, err)
		}
	}
	if err := st.Close(); err != nil {
		return err
	}
	return tx.Commit()
}

// Verify reads a deterministic sample of records back, calling read for
// each index in ascending order, and returns the first error. A sample as
// large as the plan reads every record.
func Verify(ctx context.Context, p Plan, sample int, read func(ctx context.Context, i int) error) error {
	if err := p.Validate(); err != nil {
		return err
	}
	var idx []int
	if sample >= p.Size {
		for i := 0; i < p.Size; i++ {
			idx = append(idx, i)
		}
	} else {
		r := p.Stream("verify")
		seen := map[int]bool{}
		for len(idx) < sample {
			i := r.IntN(p.Size)
			if !seen[i] {
				seen[i] = true
				idx = append(idx, i)
			}
		}
		sort.Ints(idx)
	}
	for _, i := range idx {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := read(ctx, i); err != nil {
			return fmt.Errorf("seed: verify record %d: %w", i, err)
		}
	}
	return nil
}

// Checksum is "sha256:<hex>" over every row of each table, in the order
// given, rows in rowid order. Each value is hashed with its type and, for
// text and blobs, its length, so neither a change of type nor a character
// moved between columns goes unnoticed.
func Checksum(ctx context.Context, db *sql.DB, tables ...string) (string, error) {
	if len(tables) == 0 {
		return "", errors.New("seed: Checksum needs at least one table")
	}
	for _, t := range tables {
		if err := checkIdent("table", t); err != nil {
			return "", err
		}
	}
	h := sha256.New()
	var num [8]byte
	writeLen := func(tag byte, b []byte) {
		h.Write([]byte{tag})
		binary.BigEndian.PutUint64(num[:], uint64(len(b)))
		h.Write(num[:])
		h.Write(b)
	}
	for _, t := range tables {
		writeLen('T', []byte(t))
		rows, err := db.QueryContext(ctx, "SELECT * FROM "+t+" ORDER BY rowid")
		if err != nil {
			return "", fmt.Errorf("seed: checksum of %s: %w", t, err)
		}
		cols, err := rows.Columns()
		if err != nil {
			rows.Close()
			return "", err
		}
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for k := range vals {
			ptrs[k] = &vals[k]
		}
		for rows.Next() {
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				return "", err
			}
			h.Write([]byte{'R'})
			for _, v := range vals {
				switch x := v.(type) {
				case nil:
					h.Write([]byte{'n'})
				case int64:
					h.Write([]byte{'i'})
					binary.BigEndian.PutUint64(num[:], uint64(x))
					h.Write(num[:])
				case float64:
					h.Write([]byte{'f'})
					binary.BigEndian.PutUint64(num[:], math.Float64bits(x))
					h.Write(num[:])
				case string:
					writeLen('s', []byte(x))
				case []byte:
					writeLen('b', x)
				case bool:
					h.Write([]byte{'i'})
					var n uint64
					if x {
						n = 1
					}
					binary.BigEndian.PutUint64(num[:], n)
					h.Write(num[:])
				case time.Time:
					writeLen('s', []byte(x.UTC().Format(time.RFC3339Nano)))
				default:
					rows.Close()
					return "", fmt.Errorf("seed: checksum of %s: a value of type %T", t, v)
				}
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return "", err
		}
		rows.Close()
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}
