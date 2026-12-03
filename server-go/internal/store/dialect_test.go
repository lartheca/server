package store

import (
	"testing"
	"time"
)

func TestRebind(t *testing.T) {
	pg := FromDB(nil, Postgres)
	for in, want := range map[string]string{
		`SELECT a FROM t WHERE x = ? AND y IS NOT DISTINCT FROM ?`: `SELECT a FROM t WHERE x = $1 AND y IS NOT DISTINCT FROM $2`,
		`WHERE k IN ('a?', 'it''s ?') AND v = ?`:                   `WHERE k IN ('a?', 'it''s ?') AND v = $1`,
		`SELECT 1`:                                                 `SELECT 1`,
	} {
		if got := pg.q(in); got != want {
			t.Errorf("postgres q(%q) = %q, want %q", in, got, want)
		}
		if got := FromDB(nil, SQLite).q(in); got != in {
			t.Errorf("sqlite q(%q) = %q, want it unchanged", in, got)
		}
	}
}

func TestDBTimeScan(t *testing.T) {
	want := time.Date(2026, 1, 2, 3, 4, 5, 678_000_000, time.UTC)
	for _, src := range []any{want, want.In(time.FixedZone("CET", 3600)), "2026-01-02T03:04:05.678Z", []byte("2026-01-02T03:04:05.678Z")} {
		var got time.Time
		if err := (dbTime{&got}).Scan(src); err != nil || !got.Equal(want) || got.Location() != time.UTC {
			t.Errorf("Scan(%#v) = %v, %v; want %v UTC", src, got, err, want)
		}
	}
	for _, src := range []any{nil, int64(42), "yesterday"} {
		var got time.Time
		if err := (dbTime{&got}).Scan(src); err == nil {
			t.Errorf("Scan(%#v) succeeded, want an error", src)
		}
	}
}

func TestTimeArgTruncatesToMillisecond(t *testing.T) {
	got := timeArg(time.Date(2026, 1, 2, 3, 4, 5, 678901234, time.FixedZone("CET", 3600)))
	if got != "2026-01-02T02:04:05.678Z" {
		t.Fatalf("timeArg = %#v", got)
	}
}
