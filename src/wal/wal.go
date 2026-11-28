package wal

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"sync"
)

// if the server crashed, all the changes that happened to the pages in the buffer pool
// would never reach the disk. the log fixes this: every change is appended here first

const (
	// log file header
	logMagic      uint32 = 0x4C41574D // "MWAL" in little endian
	logVersion    uint32 = 1
	logHeaderSize        = 8 // magic u32 + version u32
)

var ErrRecordTooLarge = errors.New("wal: record before/after is larger than 65535 bytes")

// LSN is the offset in the log file where a record starts
type LSN uint64

type RecordType uint8

const (
	RecInsert RecordType = iota + 1
	RecUpdate
	RecDelete
	RecNewPage
	RecSetNext
)

// Record is one change to one page.
// LSN is not stored on disk, it is the record's offset in the file.
//
// on disk layout (little endian):
// | length u32 | crc u32 | type u8 | pageId u16 | slot u16 | nextPageId u16 | beforeLen u16 | before | afterLen u16 | after |
//
// length = number of bytes after the crc field (the payload)
// crc    = crc32 of the payload
type Record struct {
	LSN        LSN
	Type       RecordType
	PageID     uint16
	Slot       uint16
	NextPageID uint16 // only used by RecSetNext
	Before     []byte // Delete, Update
	After      []byte // Insert, Update
}

const (
	recordHeaderSize = 8 // length + crc
	// type + pageId + slot + nextPageId + beforeLen + afterLen
	fixedPayloadSize = 1 + 2 + 2 + 2 + 2 + 2
)

var (
	ErrShortRecord = errors.New("wal: record is truncated")
	ErrBadChecksum = errors.New("wal: record checksum mismatch")
	ErrBadRecord   = errors.New("wal: record is malformed")
)

// encode record into bytes ready to be appended to the log
func encodeRecord(r *Record) []byte {
	payloadSize := fixedPayloadSize + len(r.Before) + len(r.After)
	buf := make([]byte, recordHeaderSize+payloadSize)

	// write the payload first, the crc is computed over it
	p := buf[recordHeaderSize:]
	p[0] = byte(r.Type)
	binary.LittleEndian.PutUint16(p[1:3], r.PageID)
	binary.LittleEndian.PutUint16(p[3:5], r.Slot)
	binary.LittleEndian.PutUint16(p[5:7], r.NextPageID)

	pos := 7
	binary.LittleEndian.PutUint16(p[pos:pos+2], uint16(len(r.Before)))
	pos += 2
	pos += copy(p[pos:], r.Before)

	binary.LittleEndian.PutUint16(p[pos:pos+2], uint16(len(r.After)))
	pos += 2
	copy(p[pos:], r.After)

	binary.LittleEndian.PutUint32(buf[0:4], uint32(payloadSize))
	binary.LittleEndian.PutUint32(buf[4:8], crc32.ChecksumIEEE(p))
	return buf
}

// decode one record from the start of data, returns the record and how many bytes it used.
// ErrShortRecord and ErrBadChecksum both mean a torn tail: recovery stops there
func decodeRecord(data []byte) (*Record, int, error) {
	if len(data) < recordHeaderSize {
		return nil, 0, ErrShortRecord
	}
	payloadSize := int(binary.LittleEndian.Uint32(data[0:4]))
	storedCRC := binary.LittleEndian.Uint32(data[4:8])

	if len(data) < recordHeaderSize+payloadSize {
		return nil, 0, ErrShortRecord
	}
	p := data[recordHeaderSize : recordHeaderSize+payloadSize]
	if crc32.ChecksumIEEE(p) != storedCRC {
		return nil, 0, ErrBadChecksum
	}
	// crc is fine, but the lengths inside must still agree with the payload size
	if payloadSize < fixedPayloadSize {
		return nil, 0, ErrBadRecord
	}

	r := &Record{
		Type:       RecordType(p[0]),
		PageID:     binary.LittleEndian.Uint16(p[1:3]),
		Slot:       binary.LittleEndian.Uint16(p[3:5]),
		NextPageID: binary.LittleEndian.Uint16(p[5:7]),
	}

	pos := 7
	beforeLen := int(binary.LittleEndian.Uint16(p[pos : pos+2]))
	pos += 2
	if pos+beforeLen+2 > len(p) {
		return nil, 0, ErrBadRecord
	}
	r.Before = append([]byte(nil), p[pos:pos+beforeLen]...) // copy, data's buffer may be reused
	pos += beforeLen

	afterLen := int(binary.LittleEndian.Uint16(p[pos : pos+2]))
	pos += 2
	if pos+afterLen != len(p) {
		return nil, 0, ErrBadRecord
	}
	r.After = append([]byte(nil), p[pos:pos+afterLen]...)

	return r, recordHeaderSize + payloadSize, nil
}

type Log struct {
	mu         sync.Mutex
	f          *os.File
	buf        []byte // buffer to store logs before we flush them to the log file
	nextLSN    LSN    // where the next record will start
	flushedLSN LSN    // end offset of durable data: record at lsn is durable when lsn < flushedLSN
	failed     error  // set when a write or fsync fails; the log can't be trusted after that
}

// iterators that iterate over log file and flush the changes that not yet applied to disk
type Iterator struct {
	data []byte // log file bytes from base to flushedLSN
	base LSN    // LSN of data[0]
	pos  int
	done bool
	err  error
}

// create or open, validate header, truncate torn tail
func Open(path string) (*Log, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0644)
	if err != nil {
		return nil, fmt.Errorf("wal: open %s: %w", path, err)
	}

	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("wal: stat %s: %w", path, err)
	}

	// new file: write the header and make it durable
	if info.Size() == 0 {
		header := make([]byte, logHeaderSize)
		binary.LittleEndian.PutUint32(header[0:4], logMagic)
		binary.LittleEndian.PutUint32(header[4:8], logVersion)
		if _, err := f.WriteAt(header, 0); err != nil {
			f.Close()
			return nil, fmt.Errorf("wal: write header: %w", err)
		}
		if err := f.Sync(); err != nil {
			f.Close()
			return nil, fmt.Errorf("wal: sync header: %w", err)
		}
		return &Log{f: f, nextLSN: logHeaderSize, flushedLSN: logHeaderSize}, nil
	}

	// read the whole file
	// better approach is having a checkpoints but thats fine
	data, err := io.ReadAll(f)
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("wal: read %s: %w", path, err)
	}

	// validate header
	if len(data) < logHeaderSize {
		f.Close()
		return nil, fmt.Errorf("wal: %s is too small to be a log file", path)
	}
	if magic := binary.LittleEndian.Uint32(data[0:4]); magic != logMagic {
		f.Close()
		return nil, fmt.Errorf("wal: %s is not a log file (magic %#x)", path, magic)
	}
	if version := binary.LittleEndian.Uint32(data[4:8]); version != logVersion {
		f.Close()
		return nil, fmt.Errorf("wal: %s has unsupported version %d", path, version)
	}

	// walk the records to find where the valid log ends
	end := logHeaderSize
	for end < len(data) {
		_, n, err := decodeRecord(data[end:])
		if errors.Is(err, ErrShortRecord) || errors.Is(err, ErrBadChecksum) {
			break // this is a currupted data (tron tail)
		}
		if err != nil {
			f.Close()
			return nil, fmt.Errorf("wal: record at offset %d: %w", end, err)
		}
		end += n
	}

	// if there a currupted log line (torn tail) truncate it
	if end < len(data) {
		if err := f.Truncate(int64(end)); err != nil {
			f.Close()
			return nil, fmt.Errorf("wal: truncate torn tail at %d: %w", end, err)
		}
		if err := f.Sync(); err != nil {
			f.Close()
			return nil, fmt.Errorf("wal: sync after truncate: %w", err)
		}
	}

	return &Log{f: f, nextLSN: LSN(end), flushedLSN: LSN(end)}, nil
}

// encode and store temprary in buffer
func (l *Log) Append(r *Record) (LSN, error) {
	if len(r.Before) > 0xFFFF || len(r.After) > 0xFFFF {
		return 0, ErrRecordTooLarge
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	lsn := l.nextLSN
	data := encodeRecord(r)
	l.buf = append(l.buf, data...)
	l.nextLSN += LSN(len(data))

	r.LSN = lsn
	return lsn, nil
}

// guarantees the record starting at upTo is durable.
func (l *Log) Flush(upTo LSN) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.failed != nil {
		return l.failed
	}

	// already durable
	if upTo < l.flushedLSN {
		return nil
	}

	if upTo >= l.nextLSN {
		return fmt.Errorf("wal: flush up to %d, but the log ends at %d", upTo, l.nextLSN)
	}

	// write the whole buffer, (patch write) on a single fsync call
	if _, err := l.f.WriteAt(l.buf, int64(l.flushedLSN)); err != nil {
		l.failed = fmt.Errorf("wal: write at %d: %w", l.flushedLSN, err)
		return l.failed
	}
	// after a failed fsync the kernel may drop the unwritten pages and clear the error,
	// so a retry could "succeed" without the data on disk. never retry, stay failed
	if err := l.f.Sync(); err != nil {
		l.failed = fmt.Errorf("wal: fsync: %w", err)
		return l.failed
	}

	l.flushedLSN = l.nextLSN
	// clear the buffer
	l.buf = l.buf[:0]
	return nil
}

func (l *Log) FlushedLSN() LSN {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.flushedLSN
}

// for recovery; stops at the first torn record or after finish
func (l *Log) Iterator(from LSN) (*Iterator, error) {
	l.mu.Lock()
	end := l.flushedLSN
	l.mu.Unlock()

	// from has to be a valid log line after header
	if from < logHeaderSize {
		return nil, fmt.Errorf("wal: iterator from %d is inside the header (records start at %d)", from, logHeaderSize)
	}
	if from > end {
		return nil, fmt.Errorf("wal: iterator from %d is past the durable end %d", from, end)
	}

	data := make([]byte, end-from)
	if _, err := l.f.ReadAt(data, int64(from)); err != nil {
		return nil, fmt.Errorf("wal: read log from %d to %d: %w", from, end, err)
	}

	return &Iterator{data: data, base: from}, nil
}

// make every appended record durable, used at the end of a statement before saying "OK"
func (l *Log) FlushAll() error {
	l.mu.Lock()
	pending := l.nextLSN > l.flushedLSN
	last := l.nextLSN - 1 // any LSN inside the last record works for Flush
	l.mu.Unlock()

	if !pending {
		return nil
	}
	return l.Flush(last)
}

// LSN of the first record in the log, where recovery starts
func (l *Log) FirstLSN() LSN { return logHeaderSize }

// returns the next record.
// (rec, true, nil) a record
//
//	(nil, false, nil) end of log
//	(nil, false, err) something is wrong (torn or invalid checksum)
func (it *Iterator) Next() (*Record, bool, error) {
	if it.err != nil {
		return nil, false, it.err
	}
	if it.done || it.pos >= len(it.data) {
		it.done = true
		return nil, false, nil
	}

	rec, n, err := decodeRecord(it.data[it.pos:])
	if errors.Is(err, ErrShortRecord) || errors.Is(err, ErrBadChecksum) {
		it.done = true
		return nil, false, nil
	}
	if err != nil {
		it.err = fmt.Errorf("wal: record at %d: %w", it.base+LSN(it.pos), err)
		return nil, false, it.err
	}

	rec.LSN = it.base + LSN(it.pos)
	it.pos += n
	return rec, true, nil
}

// flush then close the file
func (l *Log) Close() error {
	l.mu.Lock()
	pending := l.nextLSN > l.flushedLSN
	last := l.nextLSN - 1
	l.mu.Unlock()

	var flushErr error
	if pending {
		flushErr = l.Flush(last)
	}
	if err := l.f.Close(); err != nil && flushErr == nil {
		return fmt.Errorf("wal: close: %w", err)
	}
	return flushErr
}
