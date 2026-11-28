package recovery

import (
	"fmt"
	"path/filepath"
	"sort"
	"testing"

	"mydb/src/storageLayer"
	tablemanager "mydb/src/tableManager"
	"mydb/src/wal"
)

type db struct {
	dm  *storageLayer.DiskManager
	log *wal.Log
	bm  *storageLayer.BufferManager
}

// open the files the same way main does, and replay the log
func openDB(t *testing.T, dir string) (*db, int) {
	t.Helper()
	dm, err := storageLayer.OpenDiskManager(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	log, err := wal.Open(filepath.Join(dir, "test.wal"))
	if err != nil {
		t.Fatal(err)
	}
	bm, err := storageLayer.NewBufferManager(3, dm) // small pool: forces evictions
	if err != nil {
		t.Fatal(err)
	}
	bm.SetLog(log)

	redone, err := Recover(bm, log)
	if err != nil {
		t.Fatal(err)
	}
	return &db{dm: dm, log: log, bm: bm}, redone
}

// a crash: the log is durable (each statement flushes it) but dirty pages
// still in the buffer pool never reach disk
func (d *db) crash(t *testing.T) {
	t.Helper()
	if err := d.log.Close(); err != nil {
		t.Fatal(err)
	}
	d.dm.Close()
}

func scanAll(t *testing.T, th *tablemanager.TableHeap) []string {
	t.Helper()
	s := th.NewScanner()
	defer s.Close()
	var rows []string
	for {
		_, data, ok, err := s.Next()
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
		rows = append(rows, string(data))
	}
	sort.Strings(rows)
	return rows
}

func TestRecoverAfterCrash(t *testing.T) {
	dir := t.TempDir()
	d, _ := openDB(t, dir)

	th, err := tablemanager.NewTableHeap(d.bm)
	if err != nil {
		t.Fatal(err)
	}
	// enough rows for many pages, so SetNext records and evictions happen
	var rids []storageLayer.RecordID
	for i := 0; i < 300; i++ {
		rid, err := th.Insert([]byte(fmt.Sprintf("row-%03d-padding-padding-padding", i)))
		if err != nil {
			t.Fatal(err)
		}
		rids = append(rids, rid)
	}
	for _, rid := range rids[250:] {
		if err := th.Delete(rid); err != nil {
			t.Fatal(err)
		}
	}
	// grow some rows so a few of them have to move to another page
	for _, rid := range rids[:20] {
		if _, _, err := th.Update(rid, make([]byte, 300)); err != nil {
			t.Fatal(err)
		}
	}
	// expected rows, built without scanning: a scan would evict (and write) every dirty page
	var want []string
	for i := 0; i < 20; i++ {
		want = append(want, string(make([]byte, 300)))
	}
	for i := 20; i < 250; i++ {
		want = append(want, fmt.Sprintf("row-%03d-padding-padding-padding", i))
	}
	sort.Strings(want)
	firstPage := th.FirstPageId()
	if err := d.log.FlushAll(); err != nil {
		t.Fatal(err)
	}
	d.crash(t)

	d2, redone := openDB(t, dir)
	if redone == 0 {
		t.Fatal("recovery redid nothing, the test did not exercise it")
	}
	th2, err := tablemanager.OpenTableHeap(d2.bm, firstPage)
	if err != nil {
		t.Fatal(err)
	}
	got := scanAll(t, th2)
	if len(got) != len(want) {
		t.Fatalf("after recovery: %d rows, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("row %d differs after recovery", i)
		}
	}

	// crash again before anything is flushed: recovery must run again with the same result
	d2.crash(t)
	d3, _ := openDB(t, dir)
	defer d3.crash(t)
	th3, err := tablemanager.OpenTableHeap(d3.bm, firstPage)
	if err != nil {
		t.Fatal(err)
	}
	if got := scanAll(t, th3); len(got) != len(want) {
		t.Fatalf("after second recovery: %d rows, want %d", len(got), len(want))
	}
}

func TestRecoverSkipsChangesAlreadyOnDisk(t *testing.T) {
	dir := t.TempDir()
	d, _ := openDB(t, dir)
	th, err := tablemanager.NewTableHeap(d.bm)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		if _, err := th.Insert([]byte(fmt.Sprintf("row-%d", i))); err != nil {
			t.Fatal(err)
		}
	}
	// clean shutdown: every page reaches disk
	if err := d.bm.FlushAll(); err != nil {
		t.Fatal(err)
	}
	d.crash(t)

	d2, redone := openDB(t, dir)
	defer d2.crash(t)
	if redone != 0 {
		t.Fatalf("redid %d changes, want 0: every page already had them", redone)
	}
}
