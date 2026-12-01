package library

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"
)

// memStore is an in-memory Store for tests.
type memStore struct {
	items map[string]string // key -> itemID ("movie:Title:Year", "ep:Series:S:E")
	files map[string]*FileRecord
	seq   int
}

func newMemStore() *memStore {
	return &memStore{items: map[string]string{}, files: map[string]*FileRecord{}}
}

func (m *memStore) id(prefix string) string { m.seq++; return fmt.Sprintf("%s%d", prefix, m.seq) }

func (m *memStore) Files(context.Context, string) (map[string]FileRecord, error) {
	out := map[string]FileRecord{}
	for p, r := range m.files {
		out[p] = *r
	}
	return out, nil
}

func (m *memStore) ensure(key string) string {
	if id, ok := m.items[key]; ok {
		return id
	}
	id := m.id("item")
	m.items[key] = id
	return id
}

func (m *memStore) EnsureMovie(_ context.Context, _ string, mv Movie) (string, error) {
	return m.ensure(fmt.Sprintf("movie:%s:%d", mv.Title, mv.Year)), nil
}

func (m *memStore) EnsureEpisode(_ context.Context, _ string, e Episode) (string, error) {
	m.ensure("series:" + e.Series)
	return m.ensure(fmt.Sprintf("ep:%s:%d:%d", e.Series, e.Season, e.Episode)), nil
}

func (m *memStore) AddFile(_ context.Context, itemID string, f FileInfo) error {
	m.files[f.Path] = &FileRecord{ID: m.id("file"), ItemID: itemID, Path: f.Path, Size: f.Size, MTime: f.MTime}
	return nil
}

func (m *memStore) UpdateFile(_ context.Context, fileID string, f FileInfo) error {
	for _, r := range m.files {
		if r.ID == fileID {
			r.Size, r.MTime, r.Missing = f.Size, f.MTime, false
			return nil
		}
	}
	return fmt.Errorf("no file %s", fileID)
}

func (m *memStore) MarkMissing(_ context.Context, ids []string, _ time.Time) error {
	for _, r := range m.files {
		for _, id := range ids {
			if r.ID == id {
				r.Missing = true
			}
		}
	}
	return nil
}

func (m *memStore) keys() []string {
	var k []string
	for key := range m.items {
		k = append(k, key)
	}
	sort.Strings(k)
	return k
}

func write(t *testing.T, root, rel string, size int) string {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestScanIndexesMoviesAndEpisodes(t *testing.T) {
	root := t.TempDir()
	write(t, root, "Movies/The Matrix (1999)/The Matrix (1999).mkv", 10)
	write(t, root, "Movies/The Matrix (1999)/Extras/Making of.mkv", 10)
	write(t, root, "Movies/The Matrix (1999)/The Matrix (1999).fr.srt", 1)
	write(t, root, "Shows/Breaking Bad (2008)/Season 01/Breaking Bad - S01E01.mkv", 10)
	write(t, root, "Shows/Breaking Bad (2008)/Season 01/Breaking Bad - S01E02.mkv", 10)
	write(t, root, "Shows/Breaking Bad (2008)/Season 01/sample.mkv", 1)
	write(t, root, "Downloads/Inception.2010.mkv.!qB", 5)

	st := newMemStore()
	sc := Scanner{Store: st}
	lib := Library{ID: "lib1", Universe: "video", Paths: []string{filepath.Join(root, "Movies"), filepath.Join(root, "Shows")}}

	rep, err := sc.Scan(context.Background(), lib)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Added != 3 || len(rep.FileErrors) != 0 {
		t.Fatalf("report %+v", rep)
	}
	want := []string{"ep:Breaking Bad:1:1", "ep:Breaking Bad:1:2", "movie:The Matrix:1999", "series:Breaking Bad"}
	if got := st.keys(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("items %v, want %v", got, want)
	}

	// Second scan: nothing changed.
	rep, _ = sc.Scan(context.Background(), lib)
	if rep.Added != 0 || rep.Unchanged != 3 || rep.Updated != 0 || rep.Missing != 0 {
		t.Fatalf("rescan report %+v", rep)
	}
}

func TestScanDetectsChangesAndMissingFiles(t *testing.T) {
	root := t.TempDir()
	a := write(t, root, "A (2001).mkv", 10)
	b := write(t, root, "B (2002).mkv", 10)
	write(t, root, "C (2003).mkv", 10) // keeps the root non-empty

	st := newMemStore()
	sc := Scanner{Store: st}
	lib := Library{ID: "lib", Universe: "video", Paths: []string{root}}
	if _, err := sc.Scan(context.Background(), lib); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(a, make([]byte, 20), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(b); err != nil {
		t.Fatal(err)
	}

	rep, err := sc.Scan(context.Background(), lib)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Updated != 1 || rep.Missing != 1 || rep.Unchanged != 1 {
		t.Fatalf("report %+v", rep)
	}
	if !st.files[b].Missing || st.files[a].Size != 20 {
		t.Fatalf("store not updated: a=%+v b=%+v", st.files[a], st.files[b])
	}

	// The file comes back: no longer missing, same item.
	write(t, root, "B (2002).mkv", 10)
	rep, _ = sc.Scan(context.Background(), lib)
	if rep.Updated != 1 || st.files[b].Missing {
		t.Fatalf("restored file: report %+v, record %+v", rep, st.files[b])
	}
}

func TestUnmountedRootDoesNotWipeLibrary(t *testing.T) {
	root := t.TempDir()
	media := filepath.Join(root, "nas")
	write(t, media, "Movie (2020).mkv", 10)

	st := newMemStore()
	sc := Scanner{Store: st}
	lib := Library{ID: "lib", Universe: "video", Paths: []string{media}}
	if _, err := sc.Scan(context.Background(), lib); err != nil {
		t.Fatal(err)
	}

	// Simulate an unmounted share: the mount point exists but is empty.
	if err := os.RemoveAll(media); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(media, 0o755); err != nil {
		t.Fatal(err)
	}

	rep, err := sc.Scan(context.Background(), lib)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Missing != 0 || len(rep.FileErrors) != 1 {
		t.Fatalf("report %+v", rep)
	}
	for _, f := range st.files {
		if f.Missing {
			t.Fatal("file marked missing while its root was unavailable")
		}
	}
}

func TestUnreadableFolderDoesNotFlagItsFiles(t *testing.T) {
	root := t.TempDir()
	write(t, root, "locked/Film (2000).mkv", 1)
	write(t, root, "Other (2001).mkv", 1)
	st := newMemStore()
	sc := &Scanner{Store: st}
	lib := Library{ID: "l", Universe: "video", Paths: []string{root}}
	if _, err := sc.Scan(context.Background(), lib); err != nil {
		t.Fatal(err)
	}

	locked := filepath.Join(root, "locked")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	if _, err := os.ReadDir(locked); err == nil {
		t.Skip("permissions are not enforced (running as root)")
	}

	rep, err := sc.Scan(context.Background(), lib)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Missing != 0 || len(rep.FileErrors) != 1 {
		t.Errorf("report = %+v, want no missing file and one error", rep)
	}
}

func TestScanRejectsOtherUniverses(t *testing.T) {
	sc := Scanner{Store: newMemStore()}
	if _, err := sc.Scan(context.Background(), Library{Universe: "music"}); err != ErrUnsupportedUniverse {
		t.Fatalf("err = %v", err)
	}
}

func TestScanStopsOnCancel(t *testing.T) {
	root := t.TempDir()
	write(t, root, "A (2001).mkv", 1)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sc := Scanner{Store: newMemStore()}
	if _, err := sc.Scan(ctx, Library{ID: "l", Universe: "video", Paths: []string{root}}); err == nil {
		t.Fatal("expected context error")
	}
}
