package index

import (
	"math/rand"
	"mydb/src/storageLayer"
	"reflect"
	"sort"
	"testing"
)

func ridKey(v int64, page, slot uint16) Key {
	return EncodeIntKey(v, storageLayer.RecordID{PageId: page, SlotNumber: slot})
}

// scanValues runs ScanInt and returns the values it saw, in order
func scanValues(t *testing.T, tree *BPlusTree, op Op, v int64) []int64 {
	t.Helper()
	it, err := tree.ScanInt(v, op)
	if err != nil {
		t.Fatalf("ScanInt: %v", err)
	}
	defer it.Close()
	var out []int64
	for {
		k, ok, err := it.Next()
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		if !ok {
			return out
		}
		val, _ := DecodeIntKey(k)
		out = append(out, val)
	}
}

// the run of one value crosses several leaves
func TestLookupManyRowsSameValue(t *testing.T) {
	tt := newTestTree(t, 4, 3, 64)
	mustInsert(t, tt.tree, 1, 2, 3, 7, 8, 9)
	var want []storageLayer.RecordID
	for slot := uint16(0); slot < 30; slot++ {
		rid := storageLayer.RecordID{PageId: 5, SlotNumber: slot}
		if err := tt.tree.Insert(EncodeIntKey(5, rid)); err != nil {
			t.Fatal(err)
		}
		want = append(want, rid)
	}

	got, err := tt.tree.LookupInt(5)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("LookupInt(5) = %v\nwant %v", got, want)
	}
}

func TestLookupMissingValue(t *testing.T) {
	tt := newTestTree(t, 4, 3, 64)
	mustInsert(t, tt.tree, 2, 4, 6, 8, 10, 12)
	for _, v := range []int64{-1, 0, 5, 7, 13, 100} {
		got, err := tt.tree.LookupInt(v)
		if err != nil || len(got) != 0 {
			t.Errorf("LookupInt(%d) = %v, %v; want nothing", v, got, err)
		}
	}
}

// edge case A: seek lands past the end of a leaf, the first match is in the next one
func TestLookupStartsInNextLeaf(t *testing.T) {
	tt := newTestTree(t, 2, 3, 64)
	// leaf max 2: [3, (5,{2,0})] is full, inserting 6 splits it into
	// [3] | [(5,{2,0}), 6] with separator (5,{2,0}).
	// low = (5,{0,0}) < separator, so findLeaf goes LEFT, into [3].
	for _, k := range []Key{ridKey(3, 1, 1), ridKey(5, 2, 0), ridKey(6, 1, 1)} {
		if err := tt.tree.Insert(k); err != nil {
			t.Fatal(err)
		}
	}

	// prove the setup: the seek really lands at the end of the left leaf
	leafId, leaf, _, err := tt.tree.findLeaf(IntLowerBound(5))
	if err != nil {
		t.Fatal(err)
	}
	pos, _ := leaf.search(IntLowerBound(5))
	if pos != leaf.numKeys() {
		t.Fatalf("setup wrong: seek landed at %d of %d keys", pos, leaf.numKeys())
	}
	tt.bm.UnPinPage(leafId, false)

	if got := scanValues(t, tt.tree, OpEqual, 5); !reflect.DeepEqual(got, []int64{5}) {
		t.Errorf("= 5 -> %v, want [5]", got)
	}
}

// edge case B: empty leaves in the middle of the chain are skipped
func TestScanSkipsEmptyLeaves(t *testing.T) {
	tt := newTestTree(t, 4, 3, 64)
	mustInsert(t, tt.tree, seq(1, 40)...)
	for v := int64(10); v <= 30; v++ { // empties several leaves completely
		if err := tt.tree.Delete(testKey(v)); err != nil {
			t.Fatal(err)
		}
	}
	want := append(seq(1, 9), seq(31, 40)...)
	if got := scanValues(t, tt.tree, OpGreaterThanOrEqual, 1); !reflect.DeepEqual(got, want) {
		t.Errorf(">= 1 -> %v\nwant %v", got, want)
	}
	if got := scanValues(t, tt.tree, OpGreaterThan, 9); !reflect.DeepEqual(got, seq(31, 40)) {
		t.Errorf("> 9 -> %v", got)
	}
}

func TestScanEmptyTree(t *testing.T) {
	tt := newTestTree(t, 4, 3, 64)
	for _, op := range []Op{OpEqual, OpLessThan, OpLessThanOrEqual, OpGreaterThan, OpGreaterThanOrEqual} {
		if got := scanValues(t, tt.tree, op, 5); len(got) != 0 {
			t.Errorf("op %d on empty tree -> %v", op, got)
		}
	}
}

// every operator against a sorted slice
func TestScanOpsAgainstModel(t *testing.T) {
	tt := newTestTree(t, 4, 3, 1024)
	r := rand.New(rand.NewSource(7))
	var all []int64
	slot := uint16(0)
	for i := 0; i < 600; i++ {
		v := int64(r.Intn(100) - 50) // negatives too, and many duplicates
		slot++
		if err := tt.tree.Insert(ridKey(v, 1, slot)); err != nil {
			t.Fatal(err)
		}
		all = append(all, v)
	}
	sort.Slice(all, func(i, j int) bool { return all[i] < all[j] })

	match := map[Op]func(x, v int64) bool{
		OpEqual:              func(x, v int64) bool { return x == v },
		OpLessThan:           func(x, v int64) bool { return x < v },
		OpLessThanOrEqual:    func(x, v int64) bool { return x <= v },
		OpGreaterThan:        func(x, v int64) bool { return x > v },
		OpGreaterThanOrEqual: func(x, v int64) bool { return x >= v },
	}
	for v := int64(-55); v <= 55; v++ {
		for op, f := range match {
			var want []int64
			for _, x := range all {
				if f(x, v) {
					want = append(want, x)
				}
			}
			got := scanValues(t, tt.tree, op, v)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("op %d, v %d: got %d values, want %d", op, v, len(got), len(want))
			}
		}
	}
}

// with a 3-frame pool, any leaked pin makes the 3 NewPage calls fail
func TestIteratorPinsBalanced(t *testing.T) {
	tt := newTestTree(t, 4, 3, 3)
	mustInsert(t, tt.tree, seq(1, 60)...)

	scanValues(t, tt.tree, OpGreaterThanOrEqual, 1) // full scan, ends by itself
	tt.tree.LookupInt(999)                          // nothing found
	tt.tree.LookupInt(30)                           // found

	it, err := tt.tree.ScanInt(10, OpGreaterThanOrEqual) // stopped early, then closed
	if err != nil {
		t.Fatal(err)
	}
	it.Next()
	it.Next()
	if err := it.Close(); err != nil {
		t.Fatal(err)
	}
	if err := it.Close(); err != nil { // closing twice is fine
		t.Fatal(err)
	}
	if _, ok, _ := it.Next(); ok { // Next after Close reports done
		t.Error("Next after Close returned a key")
	}

	for i := 0; i < 3; i++ {
		if _, _, err := tt.bm.NewPage(); err != nil {
			t.Fatalf("NewPage #%d: %v (a leaf is still pinned)", i+1, err)
		}
	}
}

// reaching the stop key ends the scan and unpins, even without Close
func TestStopBoundUnpinsWithoutClose(t *testing.T) {
	tt := newTestTree(t, 4, 3, 3)
	mustInsert(t, tt.tree, seq(1, 60)...)

	it, err := tt.tree.ScanInt(10, OpEqual)
	if err != nil {
		t.Fatal(err)
	}
	for {
		_, ok, err := it.Next()
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
	}
	// no Close on purpose

	for i := 0; i < 3; i++ {
		if _, _, err := tt.bm.NewPage(); err != nil {
			t.Fatalf("NewPage #%d: %v (the stop bound left a leaf pinned)", i+1, err)
		}
	}
}
