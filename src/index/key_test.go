package index

import (
	"math"
	"mydb/src/storageLayer"
	"testing"
)

func TestEncodingKeyOrder(t *testing.T) {
	values := []int64{math.MinInt64, -256, -1, 0, 1, 255, 256, math.MaxInt64}
	rids := []storageLayer.RecordID{{PageId: 1, SlotNumber: 0}, {PageId: 1, SlotNumber: 5},
		{PageId: 2, SlotNumber: 0}, {PageId: 2, SlotNumber: 1}, {PageId: 256, SlotNumber: 0}}

	for j := 0; j+1 < len(rids); j++ {

		for i := 0; i+1 < len(values); i++ {
			a := EncodeIntKey(values[i], rids[j])
			b := EncodeIntKey(values[i+1], rids[j])

			if a.Compare(b) >= 0 {
				t.Errorf("want %d < %d, but keys compare wrong:\n a=%x\n b=%x",
					values[i], values[i+1], a, b)
			}

		}
	}

}

func TestKeyRecordIDTieBreak(t *testing.T) {
	rids := []storageLayer.RecordID{{PageId: 1, SlotNumber: 0}, {PageId: 1, SlotNumber: 5},
		{PageId: 2, SlotNumber: 0}, {PageId: 2, SlotNumber: 1}, {PageId: 256, SlotNumber: 0}}

	for i := 0; i+1 < len(rids); i++ {
		a := EncodeIntKey(30, rids[i])
		b := EncodeIntKey(30, rids[i+1])
		if a.Compare(b) >= 0 {
			t.Errorf("want %d < %d, but keys compare wrong: \n a=%x\n b=%x", rids[i], rids[i+1], a, b)
		}
	}
}
