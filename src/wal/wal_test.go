package wal

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func sameRecord(a, b *Record) bool {
	return a.Type == b.Type && a.PageID == b.PageID && a.Slot == b.Slot &&
		a.NextPageID == b.NextPageID &&
		string(a.Before) == string(b.Before) && string(a.After) == string(b.After)
}

func TestEncodeDecodeRoundTrip(t *testing.T) {
	recs := []*Record{
		{Type: RecInsert, PageID: 3, Slot: 1, After: []byte("ali")},
		{Type: RecDelete, PageID: 3, Slot: 0, Before: []byte("muhammad")},
		{Type: RecUpdate, PageID: 7, Slot: 9, Before: []byte("old"), After: []byte("new value")},
		{Type: RecSetNext, PageID: 7, NextPageID: 8},
	}
	for _, want := range recs {
		data := encodeRecord(want)
		got, n, err := decodeRecord(data)
		if err != nil {
			t.Fatalf("%+v: decode error: %v", want, err)
		}
		if n != len(data) {
			t.Errorf("%+v: used %d bytes, want %d", want, n, len(data))
		}
		if !sameRecord(got, want) {
			t.Errorf("got %+v, want %+v", got, want)
		}
	}
}

func TestDecodeTornRecord(t *testing.T) {
	data := encodeRecord(&Record{Type: RecInsert, PageID: 2, Slot: 4, After: []byte("hello")})

	// every possible cut must be detected, never decoded as a record
	for cut := 0; cut < len(data); cut++ {
		if _, _, err := decodeRecord(data[:cut]); !errors.Is(err, ErrShortRecord) {
			t.Errorf("cut at %d: err = %v, want ErrShortRecord", cut, err)
		}
	}
}

func TestDecodeCorruptedRecord(t *testing.T) {
	data := encodeRecord(&Record{Type: RecInsert, PageID: 2, Slot: 4, After: []byte("hello")})
	data[len(data)-1] ^= 0xFF // flip bits in the payload

	if _, _, err := decodeRecord(data); !errors.Is(err, ErrBadChecksum) {
		t.Fatalf("err = %v, want ErrBadChecksum", err)
	}
}

func openTestLog(t *testing.T) (*Log, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.wal")
	l, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return l, path
}

func fileSize(t *testing.T, path string) int64 {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}

// read every record through the iterator
func readAll(t *testing.T, l *Log) []*Record {
	t.Helper()
	it, err := l.Iterator(l.FirstLSN())
	if err != nil {
		t.Fatal(err)
	}
	var recs []*Record
	for {
		rec, ok, err := it.Next()
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			return recs
		}
		recs = append(recs, rec)
	}
}

func TestOpenNewLog(t *testing.T) {
	l, path := openTestLog(t)
	defer l.Close()

	if got := fileSize(t, path); got != logHeaderSize {
		t.Errorf("new log is %d bytes, want %d", got, logHeaderSize)
	}
	if got := l.FlushedLSN(); got != logHeaderSize {
		t.Errorf("FlushedLSN = %d, want %d", got, logHeaderSize)
	}
}

func TestOpenRejectsOtherFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not.wal")
	if err := os.WriteFile(path, []byte("hello, not a log"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path); err == nil {
		t.Fatal("expected an error for a file with a bad magic number")
	}
}

func TestAppendIsNotDurableUntilFlush(t *testing.T) {
	l, path := openTestLog(t)
	defer l.Close()

	a, _ := l.Append(&Record{Type: RecInsert, PageID: 1, After: []byte("a")})
	b, _ := l.Append(&Record{Type: RecInsert, PageID: 1, Slot: 1, After: []byte("bb")})

	if a != logHeaderSize || b <= a {
		t.Fatalf("LSNs = %d, %d", a, b)
	}
	if fileSize(t, path) != logHeaderSize || l.FlushedLSN() != logHeaderSize {
		t.Fatal("Append wrote to the file before Flush")
	}

	if err := l.Flush(b); err != nil {
		t.Fatal(err)
	}
	if l.FlushedLSN() <= b {
		t.Fatalf("FlushedLSN = %d, record at %d is not durable", l.FlushedLSN(), b)
	}
	if fileSize(t, path) != int64(l.FlushedLSN()) {
		t.Fatalf("file size %d != FlushedLSN %d", fileSize(t, path), l.FlushedLSN())
	}
}

func TestFlushBoundaries(t *testing.T) {
	l, _ := openTestLog(t)
	defer l.Close()

	// a page that was never logged has pageLSN 0
	if err := l.Flush(0); err != nil {
		t.Fatalf("Flush(0) = %v, want no-op", err)
	}
	lsn, _ := l.Append(&Record{Type: RecInsert, After: []byte("x")})
	if err := l.Flush(lsn); err != nil {
		t.Fatal(err)
	}
	if err := l.Flush(lsn); err != nil {
		t.Fatalf("second Flush = %v, want no-op", err)
	}
	if err := l.Flush(l.FlushedLSN()); err == nil {
		t.Fatal("Flush past the last record should be an error")
	}
}

func TestAppendTooLarge(t *testing.T) {
	l, _ := openTestLog(t)
	defer l.Close()

	if _, err := l.Append(&Record{Type: RecInsert, After: make([]byte, 70000)}); !errors.Is(err, ErrRecordTooLarge) {
		t.Fatalf("err = %v, want ErrRecordTooLarge", err)
	}
}

func TestIterator(t *testing.T) {
	l, _ := openTestLog(t)
	defer l.Close()

	want := []*Record{
		{Type: RecInsert, PageID: 3, Slot: 0, After: []byte("ali")},
		{Type: RecInsert, PageID: 3, Slot: 1, After: []byte("ahmed")},
		{Type: RecDelete, PageID: 3, Slot: 0, Before: []byte("ali")},
	}
	var lsns []LSN
	for _, r := range want {
		lsn, _ := l.Append(r)
		lsns = append(lsns, lsn)
	}

	// nothing flushed yet: the iterator only sees durable records
	if got := readAll(t, l); len(got) != 0 {
		t.Fatalf("got %d records before flush, want 0", len(got))
	}

	if err := l.FlushAll(); err != nil {
		t.Fatal(err)
	}
	got := readAll(t, l)
	if len(got) != len(want) {
		t.Fatalf("got %d records, want %d", len(got), len(want))
	}
	for i := range want {
		if !sameRecord(got[i], want[i]) || got[i].LSN != lsns[i] {
			t.Errorf("record %d = %+v (lsn %d), want %+v (lsn %d)", i, got[i], got[i].LSN, want[i], lsns[i])
		}
	}

	// start in the middle
	it, err := l.Iterator(lsns[1])
	if err != nil {
		t.Fatal(err)
	}
	if rec, ok, _ := it.Next(); !ok || rec.LSN != lsns[1] {
		t.Fatalf("iterator from %d started at %+v", lsns[1], rec)
	}

	// bad starting points
	if _, err := l.Iterator(3); err == nil {
		t.Error("Iterator inside the header should be an error")
	}
	if _, err := l.Iterator(l.FlushedLSN() + 1); err == nil {
		t.Error("Iterator past the end should be an error")
	}
}

func TestCloseFlushesAndReopenKeepsRecords(t *testing.T) {
	l, path := openTestLog(t)
	l.Append(&Record{Type: RecInsert, After: []byte("a")})
	l.Append(&Record{Type: RecInsert, Slot: 1, After: []byte("b")})
	if err := l.Close(); err != nil { // never flushed: Close must do it
		t.Fatal(err)
	}

	l2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l2.Close()
	if got := readAll(t, l2); len(got) != 2 {
		t.Fatalf("got %d records after reopen, want 2", len(got))
	}
}

func TestCrashLosesUnflushedRecords(t *testing.T) {
	l, path := openTestLog(t)
	l.Append(&Record{Type: RecInsert, After: []byte("durable")})
	l.FlushAll()
	l.Append(&Record{Type: RecInsert, Slot: 1, After: []byte("lost")})
	// crash: no Flush, no Close

	l2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l2.Close()
	got := readAll(t, l2)
	if len(got) != 1 || string(got[0].After) != "durable" {
		t.Fatalf("got %d records, want only the flushed one", len(got))
	}
}

func TestOpenTruncatesTornTail(t *testing.T) {
	l, path := openTestLog(t)
	l.Append(&Record{Type: RecInsert, After: []byte("one")})
	l.Append(&Record{Type: RecInsert, Slot: 1, After: []byte("two")})
	l.Close()
	goodSize := fileSize(t, path)

	// a crash in the middle of writing a third record
	torn := encodeRecord(&Record{Type: RecInsert, Slot: 2, After: []byte("three")})
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		t.Fatal(err)
	}
	f.Write(torn[:len(torn)/2])
	f.Close()

	l2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if fileSize(t, path) != goodSize {
		t.Fatalf("file is %d bytes after Open, want %d (torn tail cut off)", fileSize(t, path), goodSize)
	}

	// new records after the cut must be readable
	l2.Append(&Record{Type: RecInsert, Slot: 2, After: []byte("three")})
	l2.Close()
	l3, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l3.Close()
	if got := readAll(t, l3); len(got) != 3 {
		t.Fatalf("got %d records, want 3", len(got))
	}
}
