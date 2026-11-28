package recovery

import (
	"fmt"

	"mydb/src/storageLayer"
	"mydb/src/wal"
)

//recover replays the log file on startup, so if there was a crash and some changes have not reach disk
// we got those changes from log file and apply to disk

// its a redo only, as each stmt write the log first then return ok, so we do not have anything to redo

// we change pages directly not through the table heap cuz table heab append a log line for each change
// and here we o not need to log again
func Recover(bm *storageLayer.BufferManager, log *wal.Log) (int, error) {
	it, err := log.Iterator(log.FirstLSN())
	if err != nil {
		return 0, fmt.Errorf("recovery: %w", err)
	}

	redone := 0
	for {
		rec, ok, err := it.Next()
		if err != nil {
			return redone, fmt.Errorf("recovery: %w", err)
		}
		if !ok {
			return redone, nil
		}

		applied, err := redo(bm, rec)
		if err != nil {
			return redone, fmt.Errorf("recovery: record at %d (type %d, page %d, slot %d): %w",
				rec.LSN, rec.Type, rec.PageID, rec.Slot, err)
		}
		if applied {
			redone++
		}
	}
}

// apply one record to its page, unless the page already has it
func redo(bm *storageLayer.BufferManager, rec *wal.Record) (bool, error) {
	page, err := bm.FetchPage(rec.PageID)
	if err != nil {
		return false, err
	}

	// the page already has this change (it reached disk before the crash)
	if page.LSN() >= uint64(rec.LSN) {
		bm.UnPinPage(rec.PageID, false)
		return false, nil
	}

	switch rec.Type {
	case wal.RecInsert:
		slot, err := page.Insert(rec.After)
		if err != nil {
			bm.UnPinPage(rec.PageID, false)
			return false, err
		}
		// page.Insert always takes the next slot, so replaying in order gives the same slot
		if slot != int(rec.Slot) {
			bm.UnPinPage(rec.PageID, true)
			return false, fmt.Errorf("insert landed in slot %d, log says %d", slot, rec.Slot)
		}
	case wal.RecDelete:
		err = page.Delete(int(rec.Slot))
	case wal.RecUpdate:
		err = page.Update(int(rec.Slot), rec.After)
	case wal.RecSetNext:
		page.SetNextPageId(rec.NextPageID)
	default:
		err = fmt.Errorf("unknown record type %d", rec.Type)
	}
	if err != nil {
		bm.UnPinPage(rec.PageID, false)
		return false, err
	}

	page.SetLSN(uint64(rec.LSN))
	bm.UnPinPage(rec.PageID, true)
	return true, nil
}
