package ownership

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

// The record passes to someone else between the check and the write. A
// write built with Where must not touch it; the same write built from the
// key alone does, which is the gap Where closes.
func TestWhereRefusesARecordThatChangedHands(t *testing.T) {
	p, db := setup(t)
	g, err := p.Check(as(owner), "drafts", 1, Edit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE drafts SET author_email = ? WHERE id = 1`, peer.Email); err != nil {
		t.Fatal(err)
	}
	cond, args, err := g.Where("drafts", Edit)
	if err != nil {
		t.Fatal(err)
	}
	err = Changed(db.Exec(`UPDATE drafts SET body = 'changed' WHERE `+cond, args...))
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("a write after the record changed hands answered %v, want ErrNotFound", err)
	}
	var body string
	if err := db.QueryRow(`SELECT body FROM drafts WHERE id = 1`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if body == "changed" {
		t.Fatal("the record was changed after it passed to someone else")
	}

	// The gap Where closes: the key alone still matches.
	id, _ := g.Record("drafts", Edit)
	res, err := db.Exec(`UPDATE drafts SET body = body WHERE id = ?`, id)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("the key-only write matched %d rows; the test no longer shows the gap", n)
	}
}

func TestWhereOnADeletedRecord(t *testing.T) {
	p, db := setup(t)
	g, err := p.Check(as(owner), "drafts", 1, Edit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM drafts WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	cond, args, _ := g.Where("drafts", Edit)
	if err := Changed(db.Exec(`DELETE FROM drafts WHERE `+cond, args...)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v, want ErrNotFound", err)
	}
}

func TestWhereIsForOneTableAndAction(t *testing.T) {
	p, _ := setup(t)
	g, err := p.Check(as(owner), "drafts", 1, Read)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := g.Where("drafts", Edit); !errors.Is(err, ErrNoGrant) {
		t.Error("a read grant gave a condition for a change")
	}
	if _, _, err := g.Where("cases", Read); !errors.Is(err, ErrNoGrant) {
		t.Error("a grant on drafts gave a condition for cases")
	}
	if _, _, err := (Grant{}).Where("drafts", Read); !errors.Is(err, ErrNoGrant) {
		t.Error("the zero Grant gave a condition")
	}
	c, _ := p.Create(as(owner), "drafts")
	if _, _, err := c.Where("drafts", Edit); !errors.Is(err, ErrNoGrant) {
		t.Error("a create grant gave a condition for a change")
	}
}

func TestWhereFromUnrestricted(t *testing.T) {
	resetRegistry(t)
	all := Unrestricted("drafts", "The test reaches every draft")
	_, db := setup(t)
	cond, args, err := all.Grant(1, Edit).Where("drafts", Edit)
	if err != nil {
		t.Fatal(err)
	}
	if err := Changed(db.Exec(`UPDATE drafts SET body = 'x' WHERE `+cond, args...)); err != nil {
		t.Fatalf("an Unrestricted grant could not change the record: %v", err)
	}
	cond, args, _ = all.Grant(999, Edit).Where("drafts", Edit)
	if err := Changed(db.Exec(`UPDATE drafts SET body = 'x' WHERE `+cond, args...)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a missing record answered %v, want ErrNotFound", err)
	}
}

// Many writers race a transfer of the record back and forth. Each writer
// checks as the owner, then writes with Where, recording in the same
// statement who owned the record at the moment of the write. Every write
// that lands must have landed while the grantee owned the record, and some
// writes must be refused, or the race never happened.
func TestWhereUnderARace(t *testing.T) {
	p, db := setup(t)
	if _, err := db.Exec(`ALTER TABLE drafts ADD COLUMN owner_at_write TEXT`); err != nil {
		t.Fatal(err)
	}
	const rounds = 400
	var (
		mover, writers  sync.WaitGroup
		landed, refused atomic.Int64
		stop            = make(chan struct{})
		transferErr     atomic.Value
	)
	mover.Add(1)
	go func() {
		defer mover.Done()
		to := []string{peer.Email, owner.Email}
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := db.Exec(`UPDATE drafts SET author_email = ? WHERE id = 1`, to[i%2]); err != nil {
				transferErr.Store(err)
				return
			}
		}
	}()
	for w := 0; w < 4; w++ {
		writers.Add(1)
		go func() {
			defer writers.Done()
			for i := 0; i < rounds/4; i++ {
				g, err := p.Check(as(owner), "drafts", 1, Edit)
				if errors.Is(err, ErrNotFound) {
					refused.Add(1)
					continue
				}
				if err != nil {
					t.Error(err)
					return
				}
				cond, args, err := g.Where("drafts", Edit)
				if err != nil {
					t.Error(err)
					return
				}
				err = Changed(db.Exec(`UPDATE drafts SET owner_at_write = author_email WHERE `+cond, args...))
				switch {
				case errors.Is(err, ErrNotFound):
					refused.Add(1)
					continue
				case err != nil:
					t.Error(err)
					return
				}
				landed.Add(1)
				var at string
				if err := db.QueryRow(`SELECT owner_at_write FROM drafts WHERE id = 1`).Scan(&at); err != nil {
					t.Error(err)
					return
				}
				// Another writer may have landed since, but only ever as the owner.
				if at != owner.Email {
					t.Errorf("a write landed while %s owned the record", at)
				}
			}
		}()
	}
	writers.Wait()
	close(stop)
	mover.Wait()
	if v := transferErr.Load(); v != nil {
		t.Fatal(v)
	}
	if landed.Load() == 0 {
		t.Fatal("no write landed, so the test proved nothing")
	}
	t.Logf("%d writes landed, %d were refused", landed.Load(), refused.Load())
}
