package seed_test

// Contract tests for package seed, written from the contract before the
// code. A seeded dataset stands in for real use in a performance test, so
// it must be the same on every machine and every run, skewed the way real
// use is, made without the clock or the global random source, and free of
// anything that looks like a real person.

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/uppertoe/vps-app-kit/seed"
	"github.com/uppertoe/vps-app-kit/sqlitex"
)

func TestParseSize(t *testing.T) {
	good := map[string]int{
		"100": 100, "10k": 10000, "100k": 100000, "1m": 1000000,
		"10K": 10000, "1M": 1000000, "1": 1, "2500": 2500, "10000000": 10000000,
	}
	for in, want := range good {
		got, err := seed.ParseSize(in)
		if err != nil || got != want {
			t.Errorf("ParseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "0", "-1", "-10k", "1.5k", "10K0", "10kb", "k", "1g", "10000001", "1e4", " 10k", "10k ", "0x10", "+5", "１０"} {
		if got, err := seed.ParseSize(in); err == nil {
			t.Errorf("ParseSize(%q) = %d, want an error", in, got)
		}
	}
}

func TestDefaultPlanAndValidate(t *testing.T) {
	p := seed.DefaultPlan(10000)
	if p != (seed.Plan{Size: 10000, Seed: 1, Owners: 50, Tenants: 1, Skew: 1.1}) {
		t.Errorf("DefaultPlan(10000) = %+v", p)
	}
	if err := p.Validate(); err != nil {
		t.Errorf("the default plan is invalid: %v", err)
	}
	bad := []seed.Plan{
		{Size: 0, Seed: 1, Owners: 1, Tenants: 1},
		{Size: 10000001, Seed: 1, Owners: 1, Tenants: 1},
		{Size: 10, Seed: 1, Owners: 0, Tenants: 1},
		{Size: 10, Seed: 1, Owners: 1, Tenants: 0},
		{Size: 10, Seed: 1, Owners: 1, Tenants: 1, Skew: -0.1},
		{Size: 10, Seed: 1, Owners: 1, Tenants: 1, Skew: 3.01},
	}
	for _, b := range bad {
		if b.Validate() == nil {
			t.Errorf("Validate accepted %+v", b)
		}
	}
	for _, ok := range []seed.Plan{
		{Size: 1, Seed: 0, Owners: 1, Tenants: 1, Skew: 0},
		{Size: 10000000, Seed: 9, Owners: 5, Tenants: 3, Skew: 3},
	} {
		if err := ok.Validate(); err != nil {
			t.Errorf("Validate refused %+v: %v", ok, err)
		}
	}
}

func fnv64a(s string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(s))
	return h.Sum64()
}

// Stream is exactly PCG(Seed, fnv64a(name)), so its values are the same on
// any machine and can be checked against a construction made here.
func TestStreamIsTheNamedPCG(t *testing.T) {
	p := seed.DefaultPlan(100)
	p.Seed = 42
	for _, name := range []string{"notes", "owner", "verify", ""} {
		want := rand.New(rand.NewPCG(42, fnv64a(name)))
		got := p.Stream(name)
		for i := 0; i < 50; i++ {
			if g, w := got.Uint64(), want.Uint64(); g != w {
				t.Fatalf("Stream(%q) value %d = %d, want %d (PCG(seed, fnv64a(name)))", name, i, g, w)
			}
		}
	}
	a, b := p.Stream("a").Uint64(), p.Stream("b").Uint64()
	if a == b {
		t.Errorf("Stream(a) and Stream(b) start with the same value")
	}
	q := p
	q.Seed = 43
	if p.Stream("a").Uint64() == q.Stream("a").Uint64() {
		t.Errorf("seeds 42 and 43 give the same stream")
	}
}

var ownerRe = regexp.MustCompile(`^person([1-9][0-9]*)@example\.org$`)

func TestOwnersAreFictionalSkewedAndOrderFree(t *testing.T) {
	p := seed.DefaultPlan(20000)
	counts := make([]int, p.Owners+1)
	forward := make([]string, p.Size)
	for i := 0; i < p.Size; i++ {
		o := p.Owner(i)
		m := ownerRe.FindStringSubmatch(o)
		if m == nil {
			t.Fatalf("Owner(%d) = %q, want person{n}@example.org", i, o)
		}
		n, _ := strconv.Atoi(m[1])
		if n < 1 || n > p.Owners {
			t.Fatalf("Owner(%d) = %q, outside 1..%d", i, o, p.Owners)
		}
		counts[n]++
		forward[i] = o
	}
	// The draw depends only on (Seed, i), not on the order of calls.
	for i := p.Size - 1; i >= 0; i -= 7 {
		if o := p.Owner(i); o != forward[i] {
			t.Fatalf("Owner(%d) is %q called backwards, %q forwards", i, o, forward[i])
		}
	}
	for n := 2; n <= p.Owners; n++ {
		if counts[1] <= counts[n] {
			t.Errorf("owner 1 has %d rows and owner %d has %d; owner 1 must be the heaviest", counts[1], n, counts[n])
		}
	}
	uniform := float64(p.Size) / float64(p.Owners)
	if float64(counts[1]) < 3*uniform {
		t.Errorf("owner 1 has %d rows, under three times the uniform %v: the skew is too weak to be real", counts[1], uniform)
	}
	if !(counts[1] > counts[5] && counts[5] > counts[25] && counts[25] >= counts[50]/2) {
		t.Errorf("counts do not fall with rank: 1=%d 5=%d 25=%d 50=%d", counts[1], counts[5], counts[25], counts[50])
	}
	// Owners drawn for a different seed differ.
	q := p
	q.Seed = 2
	same := 0
	for i := 0; i < 1000; i++ {
		if p.Owner(i) == q.Owner(i) {
			same++
		}
	}
	if same > 600 {
		t.Errorf("seeds 1 and 2 give the same owner for %d of 1000 rows", same)
	}
}

func TestSkewZeroIsUniform(t *testing.T) {
	p := seed.DefaultPlan(50000)
	p.Skew = 0
	counts := map[string]int{}
	for i := 0; i < p.Size; i++ {
		counts[p.Owner(i)]++
	}
	if len(counts) != p.Owners {
		t.Fatalf("%d distinct owners with Skew 0, want all %d", len(counts), p.Owners)
	}
	lo, hi := p.Size, 0
	for _, c := range counts {
		lo, hi = min(lo, c), max(hi, c)
	}
	if float64(hi)/float64(lo) > 1.4 {
		t.Errorf("with Skew 0 the counts run from %d to %d, which is not uniform", lo, hi)
	}
}

func TestTenants(t *testing.T) {
	p := seed.DefaultPlan(5000)
	for i := 0; i < p.Size; i++ {
		if n := p.Tenant(i); n != 1 {
			t.Fatalf("Tenant(%d) = %d with Tenants 1", i, n)
		}
	}
	p.Tenants = 8
	counts := make([]int, 9)
	for i := 0; i < p.Size; i++ {
		n := p.Tenant(i)
		if n < 1 || n > 8 {
			t.Fatalf("Tenant(%d) = %d, outside 1..8", i, n)
		}
		counts[n]++
		if p.Tenant(i) != n {
			t.Fatalf("Tenant(%d) changed between calls", i)
		}
	}
	for n := 2; n <= 8; n++ {
		if counts[1] <= counts[n] {
			t.Errorf("tenant 1 has %d rows and tenant %d has %d; tenant 1 must be the heaviest", counts[1], n, counts[n])
		}
	}
	// Tenants are keyed separately from owners.
	same := 0
	for i := 0; i < 2000; i++ {
		o := ownerRe.FindStringSubmatch(p.Owner(i))[1]
		if o == strconv.Itoa(p.Tenant(i)) {
			same++
		}
	}
	if same == 2000 {
		t.Errorf("Tenant(i) is the owner's number for every row; the two must be drawn from separate keys")
	}
}

func TestTimeIsFixed(t *testing.T) {
	if !seed.Base.Equal(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)) || seed.Base.Location() != time.UTC {
		t.Errorf("Base = %v, want 2026-01-01T00:00:00Z", seed.Base)
	}
	p := seed.DefaultPlan(100)
	for _, i := range []int{0, 1, 59, 86400, 999999} {
		if got := p.Time(i); !got.Equal(seed.Base.Add(time.Duration(i) * time.Second)) {
			t.Errorf("Time(%d) = %v", i, got)
		}
	}
}

var (
	emailish = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+`)
	digitRun = regexp.MustCompile(`[0-9][0-9 ()-]{5,}[0-9]`)
)

func TestTextIsSafeAndDeterministic(t *testing.T) {
	p := seed.DefaultPlan(1000)
	q := p
	q.Seed = 7
	differs := 0
	for i := 0; i < p.Size; i++ {
		for _, words := range []int{1, 12, 400} {
			s := p.Text(i, words)
			if s != p.Text(i, words) {
				t.Fatalf("Text(%d, %d) changed between calls", i, words)
			}
			if len(s) > 2000 {
				t.Errorf("Text(%d, %d) is %d bytes, over 2000", i, words, len(s))
			}
			if strings.TrimSpace(s) == "" {
				t.Errorf("Text(%d, %d) is empty", i, words)
			}
			for _, r := range s {
				if unicode.IsControl(r) {
					t.Fatalf("Text(%d, %d) has a control character %U", i, words, r)
				}
			}
			if emailish.MatchString(s) || digitRun.MatchString(s) {
				t.Errorf("Text(%d, %d) = %q looks like an address or a phone number", i, words, s)
			}
			if words <= 12 && len(strings.Fields(s)) != words {
				t.Errorf("Text(%d, %d) has %d words", i, words, len(strings.Fields(s)))
			}
		}
		if p.Text(i, 12) != q.Text(i, 12) {
			differs++
		}
	}
	if differs < 900 {
		t.Errorf("seeds 1 and 7 give the same text for %d of 1000 rows", 1000-differs)
	}
}

// The package never reads the clock or the global random source: a dataset
// depends on its plan alone.
func TestNoClockOrGlobalRand(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	globalRand := regexp.MustCompile(`\brand\.(Int|IntN|Int32|Int32N|Int64|Int64N|Uint|UintN|Uint32|Uint32N|Uint64|Uint64N|N|Float32|Float64|Perm|Shuffle|NormFloat64|ExpFloat64)\(`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		for _, bad := range []string{"time.Now", "time.Since", "time.Until", `"math/rand"`, `"crypto/rand"`, "os.Getpid", "os.Hostname"} {
			if strings.Contains(src, bad) {
				t.Errorf("%s uses %s", f, bad)
			}
		}
		if m := globalRand.FindString(src); m != "" {
			t.Errorf("%s calls the global random source: %s", f, m)
		}
	}
	if len(files) == 0 {
		t.Fatal("no source files in seed/")
	}
}

func TestViaStore(t *testing.T) {
	ctx := context.Background()
	p := seed.DefaultPlan(250)
	var got []int
	if err := seed.ViaStore(ctx, p, func(_ context.Context, i int) error { got = append(got, i); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 250 {
		t.Fatalf("add was called %d times for Size 250", len(got))
	}
	for i, v := range got {
		if v != i {
			t.Fatalf("add was called with %d at position %d; it must run 0..Size-1 in order", v, i)
		}
	}

	big := seed.DefaultPlan(seed.StoreLimit + 1)
	calls := 0
	if err := seed.ViaStore(ctx, big, func(context.Context, int) error { calls++; return nil }); err == nil || calls != 0 {
		t.Errorf("ViaStore over StoreLimit: err %v after %d calls, want an error before any call", err, calls)
	}
	if seed.StoreLimit != 10000 {
		t.Errorf("StoreLimit = %d, want 10000", seed.StoreLimit)
	}
	at := seed.DefaultPlan(seed.StoreLimit)
	calls = 0
	if err := seed.ViaStore(ctx, at, func(context.Context, int) error { calls++; return nil }); err != nil || calls != seed.StoreLimit {
		t.Errorf("ViaStore at exactly StoreLimit: %v after %d calls", err, calls)
	}

	// A refusal stops the seed, and the error names the row.
	refused := errors.New("not yours")
	calls = 0
	err := seed.ViaStore(ctx, p, func(_ context.Context, i int) error {
		calls++
		if i == 137 {
			return refused
		}
		return nil
	})
	if !errors.Is(err, refused) || !strings.Contains(err.Error(), "137") || calls != 138 {
		t.Errorf("a refusal at row 137: err %v after %d calls; want it wrapped with the index, at once", err, calls)
	}

	cctx, cancel := context.WithCancel(ctx)
	calls = 0
	err = seed.ViaStore(cctx, p, func(_ context.Context, i int) error {
		calls++
		if i == 10 {
			cancel()
		}
		return nil
	})
	if err == nil || calls > 12 {
		t.Errorf("a cancelled context: err %v after %d calls", err, calls)
	}
}

func openDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sqlitex.Open(filepath.Join(t.TempDir(), "seed.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`CREATE TABLE notes (id INTEGER PRIMARY KEY, owner TEXT NOT NULL, body TEXT NOT NULL CHECK (body <> 'refuse'), created_at TEXT NOT NULL, n INTEGER, ratio REAL, blob BLOB)`); err != nil {
		t.Fatal(err)
	}
	return db
}

func noteRow(p seed.Plan) func(int) []any {
	return func(i int) []any {
		return []any{p.Owner(i), p.Text(i, 8), p.Time(i).Format(time.RFC3339), i, float64(i) / 3, []byte{byte(i)}}
	}
}

var noteCols = []string{"owner", "body", "created_at", "n", "ratio", "blob"}

func count(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM notes`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestBulk(t *testing.T) {
	ctx := context.Background()
	p := seed.DefaultPlan(12001)
	db := openDB(t)
	if err := seed.Bulk(ctx, db, p, "notes", noteCols, noteRow(p)); err != nil {
		t.Fatal(err)
	}
	if n := count(t, db); n != 12001 {
		t.Fatalf("%d rows after Bulk of 12001", n)
	}
	var owner, body string
	var n int
	if err := db.QueryRow(`SELECT owner, body, n FROM notes WHERE n = 7777`).Scan(&owner, &body, &n); err != nil {
		t.Fatal(err)
	}
	if owner != p.Owner(7777) || body != p.Text(7777, 8) {
		t.Errorf("row 7777 holds %q %q, want the plan's values", owner, body)
	}
}

func TestBulkRefusesBadInput(t *testing.T) {
	ctx := context.Background()
	p := seed.DefaultPlan(10)
	for _, c := range []struct {
		name  string
		table string
		cols  []string
	}{
		{"injected table", "notes; DROP TABLE notes", noteCols},
		{"quoted table", `"notes"`, noteCols},
		{"capital table", "Notes", noteCols},
		{"table starting with a digit", "1notes", noteCols},
		{"injected column", "notes", []string{"owner", "body) VALUES (1,2,3,4,5,6); --", "created_at", "n", "ratio", "blob"}},
		{"empty column", "notes", []string{"owner", "", "created_at", "n", "ratio", "blob"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			db := openDB(t)
			if err := seed.Bulk(ctx, db, p, c.table, c.cols, noteRow(p)); err == nil {
				t.Errorf("Bulk accepted %q %v", c.table, c.cols)
			}
			if n := count(t, db); n != 0 {
				t.Errorf("%d rows written after a refused Bulk", n)
			}
		})
	}
	t.Run("a row of the wrong length", func(t *testing.T) {
		db := openDB(t)
		err := seed.Bulk(ctx, db, p, "notes", noteCols, func(i int) []any { return noteRow(p)(i)[:5] })
		if err == nil {
			t.Errorf("Bulk accepted rows with 5 values for 6 columns")
		}
	})
}

// An error rolls back the batch it is in; earlier batches of 5000 stay.
func TestBulkBatchesOf5000(t *testing.T) {
	ctx := context.Background()
	p := seed.DefaultPlan(12000)
	db := openDB(t)
	row := noteRow(p)
	err := seed.Bulk(ctx, db, p, "notes", noteCols, func(i int) []any {
		r := row(i)
		if i == 7000 {
			r[1] = "refuse"
		}
		return r
	})
	if err == nil {
		t.Fatal("Bulk reported no error for a row the table refuses")
	}
	if n := count(t, db); n != 5000 {
		t.Errorf("%d rows after a failure at row 7000; want the first batch of 5000 only", n)
	}
}

func TestVerify(t *testing.T) {
	ctx := context.Background()
	p := seed.DefaultPlan(10000)
	var first []int
	if err := seed.Verify(ctx, p, 50, func(_ context.Context, i int) error { first = append(first, i); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(first) != 50 {
		t.Fatalf("Verify read %d rows, want 50", len(first))
	}
	if !sort.IntsAreSorted(first) {
		t.Errorf("Verify read out of order: %v", first)
	}
	seen := map[int]bool{}
	for _, i := range first {
		if i < 0 || i >= p.Size || seen[i] {
			t.Fatalf("Verify read index %d twice or out of range", i)
		}
		seen[i] = true
	}
	if first[len(first)-1]-first[0] < p.Size/4 {
		t.Errorf("Verify's sample %v covers too little of the dataset", first)
	}
	var again []int
	seed.Verify(ctx, p, 50, func(_ context.Context, i int) error { again = append(again, i); return nil })
	if fmt.Sprint(again) != fmt.Sprint(first) {
		t.Errorf("Verify read different rows on a second run")
	}

	small := seed.DefaultPlan(5)
	var all []int
	seed.Verify(ctx, small, 50, func(_ context.Context, i int) error { all = append(all, i); return nil })
	if fmt.Sprint(all) != "[0 1 2 3 4]" {
		t.Errorf("Verify of a 5-row plan with sample 50 read %v", all)
	}

	refused := errors.New("refused: not the owner")
	err := seed.Verify(ctx, p, 50, func(_ context.Context, i int) error {
		if i == first[20] {
			return refused
		}
		return nil
	})
	if !errors.Is(err, refused) {
		t.Errorf("Verify returned %v for a refused read, want the refusal", err)
	}
}

var checksumRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

func TestChecksum(t *testing.T) {
	ctx := context.Background()
	p := seed.DefaultPlan(3000)
	a, b := openDB(t), openDB(t)
	for _, db := range []*sql.DB{a, b} {
		if err := seed.Bulk(ctx, db, p, "notes", noteCols, noteRow(p)); err != nil {
			t.Fatal(err)
		}
	}
	ca, err := seed.Checksum(ctx, a, "notes")
	if err != nil {
		t.Fatal(err)
	}
	if !checksumRe.MatchString(ca) {
		t.Errorf("Checksum = %q, want sha256:<64 hex>", ca)
	}
	if cb, _ := seed.Checksum(ctx, b, "notes"); cb != ca {
		t.Errorf("the same plan in two databases gives %s and %s", ca, cb)
	}
	if again, _ := seed.Checksum(ctx, a, "notes"); again != ca {
		t.Errorf("Checksum changed between two reads")
	}

	change := func(q string, args ...any) string {
		t.Helper()
		db := openDB(t)
		seed.Bulk(ctx, db, p, "notes", noteCols, noteRow(p))
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
		c, err := seed.Checksum(ctx, db, "notes")
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	for name, c := range map[string]string{
		"one body changed":           change(`UPDATE notes SET body = body || '.' WHERE n = 1500`),
		"a NULL where a value was":   change(`UPDATE notes SET ratio = NULL WHERE n = 11`),
		"a blob changed":             change(`UPDATE notes SET blob = x'ff00' WHERE n = 12`),
		"a row deleted":              change(`DELETE FROM notes WHERE n = 2999`),
		"two rows' bodies swapped":   change(`UPDATE notes SET body = CASE n WHEN 20 THEN (SELECT body FROM notes WHERE n = 21) ELSE (SELECT body FROM notes WHERE n = 20) END WHERE n IN (20, 21)`),
		"a real changed in the last": change(`UPDATE notes SET ratio = ratio + 1e-9 WHERE n = 2998`),
	} {
		if c == ca {
			t.Errorf("%s: the checksum did not change", name)
		}
	}
	// The type of each value counts, not only its text. The blob column has
	// no affinity, so SQLite keeps the type each UPDATE gives it.
	asInt := change(`UPDATE notes SET blob = 5 WHERE n = 10`)
	asText := change(`UPDATE notes SET blob = '5' WHERE n = 10`)
	asReal := change(`UPDATE notes SET blob = 5.0 WHERE n = 10`)
	asBlob := change(`UPDATE notes SET blob = x'35' WHERE n = 10`)
	asNull := change(`UPDATE notes SET blob = NULL WHERE n = 10`)
	asEmpty := change(`UPDATE notes SET blob = '' WHERE n = 10`)
	vals := map[string]string{"integer 5": asInt, "text '5'": asText, "real 5.0": asReal, "blob x'35'": asBlob, "NULL": asNull, "empty text": asEmpty}
	for a, ca := range vals {
		for b, cb := range vals {
			if a < b && ca == cb {
				t.Errorf("%s and %s give the same checksum; each value's type must be part of it", a, b)
			}
		}
	}
	// Two adjacent text values cannot run together: "ab","c" is not "a","bc".
	ab := change(`UPDATE notes SET owner = 'ab', body = 'c' WHERE n = 30`)
	bc := change(`UPDATE notes SET owner = 'a', body = 'bc' WHERE n = 30`)
	if ab == bc {
		t.Errorf("moving a character between two adjacent values leaves the checksum unchanged")
	}

	if _, err := seed.Checksum(ctx, a, "nosuch"); err == nil {
		t.Errorf("Checksum of a missing table gave no error")
	}
	if _, err := seed.Checksum(ctx, a, "notes; DROP TABLE notes"); err == nil {
		t.Errorf("Checksum accepted an injected table name")
	}
	if count(t, a) != 3000 {
		t.Fatalf("the table is damaged after a refused Checksum")
	}
}

// The same plan gives the same values and checksum in another process.
func TestSameInAnotherProcess(t *testing.T) {
	if os.Getenv("SEED_HELPER") == "1" {
		return
	}
	here := fingerprint(t, t.TempDir())
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$", "-test.count=1")
	dir := t.TempDir()
	cmd.Env = append(os.Environ(), "SEED_HELPER=1", "SEED_HELPER_DIR="+dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helper process: %v\n%s", err, out)
	}
	var there string
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "FINGERPRINT "); ok {
			there = v
		}
	}
	if there == "" {
		t.Fatalf("the helper printed no fingerprint:\n%s", out)
	}
	if here != there {
		t.Errorf("the same plan differs between processes:\nhere  %s\nthere %s", here, there)
	}
}

func TestHelperProcess(t *testing.T) {
	if os.Getenv("SEED_HELPER") != "1" {
		t.Skip("run only as the helper of TestSameInAnotherProcess")
	}
	fmt.Println("FINGERPRINT " + fingerprint(t, os.Getenv("SEED_HELPER_DIR")))
}

func fingerprint(t *testing.T, dir string) string {
	t.Helper()
	ctx := context.Background()
	p := seed.Plan{Size: 2000, Seed: 99, Owners: 20, Tenants: 4, Skew: 1.3}
	var b strings.Builder
	for i := 0; i < p.Size; i += 97 {
		fmt.Fprintf(&b, "%s|%d|%s|%s;", p.Owner(i), p.Tenant(i), p.Time(i).Format(time.RFC3339), p.Text(i, 5))
	}
	fmt.Fprintf(&b, "%d;", p.Stream("x").Uint64())
	seed.Verify(ctx, p, 10, func(_ context.Context, i int) error { fmt.Fprintf(&b, "v%d,", i); return nil })
	db, err := sqlitex.Open(filepath.Join(dir, "fp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.Exec(`CREATE TABLE notes (id INTEGER PRIMARY KEY, owner TEXT NOT NULL, body TEXT NOT NULL CHECK (body <> 'refuse'), created_at TEXT NOT NULL, n INTEGER, ratio REAL, blob BLOB)`)
	if err := seed.Bulk(ctx, db, p, "notes", noteCols, noteRow(p)); err != nil {
		t.Fatal(err)
	}
	c, err := seed.Checksum(ctx, db, "notes")
	if err != nil {
		t.Fatal(err)
	}
	return b.String() + c
}
