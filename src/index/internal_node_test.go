package index

import (
	"bytes"
	"mydb/src/storageLayer"
	"reflect"
	"testing"
)

// ----------------------------- helpers ----------------------------- //

// testKey builds a key with a fixed RecordID, for tests that only care about the value
func testKey(v int64) Key {
	return EncodeIntKey(v, storageLayer.RecordID{PageId: 1, SlotNumber: 1})
}

// mustPanic fails the test if f returns without panicking
func mustPanic(t *testing.T, name string, f func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Errorf("%s: expected a panic, got none", name)
		}
	}()
	f()
}

// internalContents reads every child and every key value out of n
func internalContents(n *internalNode) (children []uint16, keys []int64) {
	for j := 0; j <= n.numKeys(); j++ {
		children = append(children, n.childAt(j))
	}
	for j := 0; j < n.numKeys(); j++ {
		v, _ := DecodeIntKey(n.keyAt(j))
		keys = append(keys, v)
	}
	return children, keys
}

// newTestInternal builds  [7 | 30 | 12 | 50 | 19]  using only insertEntryAt
func newTestInternal(t *testing.T, maxKeys int) *internalNode {
	t.Helper()
	n := initInternalNode(storageLayer.NewPage(), maxKeys)
	n.setChildAt(0, 7)
	n.insertEntryAt(0, testKey(30), 12)
	n.insertEntryAt(1, testKey(50), 19)
	return n
}

// ------------------------------ tests ------------------------------ //

// the byte layout everything else depends on:
// [ header 16 ][ child0 ][ key0 | child1 ][ key1 | child2 ] ...
func TestInternalOffsets(t *testing.T) {
	n := initInternalNode(storageLayer.NewPage(), maxInternalKeys)

	wantKeys := []int{18, 32, 46}
	for j, want := range wantKeys {
		if got := n.entryOffset(j); got != want {
			t.Errorf("entryOffset(%d) = %d, want %d", j, got, want)
		}
	}

	wantChildren := []int{16, 30, 44, 58}
	for j, want := range wantChildren {
		if got := n.childOffset(j); got != want {
			t.Errorf("childOffset(%d) = %d, want %d", j, got, want)
		}
	}

	if maxInternalKeys != 291 {
		t.Errorf("maxInternalKeys = %d, want 291", maxInternalKeys)
	}
	// the last child must still fit inside the page
	if end := n.childOffset(maxInternalKeys) + childSize; end > storageLayer.PageSize {
		t.Errorf("last child ends at byte %d, past the page (%d)", end, storageLayer.PageSize)
	}
}

func TestInitInternalNode(t *testing.T) {
	// a fresh page from NewPage has a SLOTTED header, like one from the buffer pool
	p := storageLayer.NewPage()
	n := initInternalNode(p, 3)

	if n.numKeys() != 0 {
		t.Errorf("numKeys = %d after init, want 0", n.numKeys())
	}
	if isLeaf(p) {
		t.Errorf("isLeaf = true after initInternalNode")
	}
	if p.Data[offsetType] != typeInternalNode {
		t.Errorf("type byte = %d, want %d", p.Data[offsetType], typeInternalNode)
	}

	// re-wrapping the same page sees the same node
	again := internalFromPage(p, 3)
	again.setChildAt(0, 7)
	if n.childAt(0) != 7 {
		t.Errorf("internalFromPage is not a view of the same page")
	}

	mustPanic(t, "initInternalNode(maxKeys=0)", func() { initInternalNode(storageLayer.NewPage(), 0) })
	mustPanic(t, "initInternalNode(maxKeys too big)", func() { initInternalNode(storageLayer.NewPage(), maxInternalKeys+1) })

	leafPage := storageLayer.NewPage()
	initLeafNode(leafPage, 4)
	mustPanic(t, "internalFromPage(leaf page)", func() { internalFromPage(leafPage, 3) })
}

// every key must stay paired with its RIGHT child through the shift
func TestInternalInsertEntryAt(t *testing.T) {
	tests := []struct {
		name         string
		pos          int
		key          int64
		child        uint16
		wantChildren []uint16
		wantKeys     []int64
	}{
		{"front", 0, 10, 4, []uint16{7, 4, 12, 19}, []int64{10, 30, 50}},
		{"middle", 1, 40, 23, []uint16{7, 12, 23, 19}, []int64{30, 40, 50}},
		{"end", 2, 70, 31, []uint16{7, 12, 19, 31}, []int64{30, 50, 70}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := newTestInternal(t, 4) // [7 | 30 | 12 | 50 | 19]

			n.insertEntryAt(tt.pos, testKey(tt.key), tt.child)

			children, keys := internalContents(n)
			if !reflect.DeepEqual(children, tt.wantChildren) {
				t.Errorf("children = %v, want %v", children, tt.wantChildren)
			}
			if !reflect.DeepEqual(keys, tt.wantKeys) {
				t.Errorf("keys = %v, want %v", keys, tt.wantKeys)
			}
		})
	}
}

// childIdxFor = number of keys <= k  (a key equal to a separator goes RIGHT)
func TestInternalChildIdxFor(t *testing.T) {
	n := newTestInternal(t, 4) // [7 | 30 | 12 | 50 | 19]

	tests := []struct {
		k    int64
		want int
	}{
		{5, 0},  // below every separator
		{29, 0}, // just below 30
		{30, 1}, // equal to a separator: right
		{45, 1}, // between 30 and 50
		{50, 2}, // equal to the last separator: right
		{99, 2}, // above every separator
	}
	for _, tt := range tests {
		if got := n.childIdxFor(testKey(tt.k)); got != tt.want {
			t.Errorf("childIdxFor(%d) = %d, want %d", tt.k, got, tt.want)
		}
	}

	// an empty internal node (only child0) always routes to child 0
	empty := initInternalNode(storageLayer.NewPage(), 4)
	empty.setChildAt(0, 7)
	if got := empty.childIdxFor(testKey(42)); got != 0 {
		t.Errorf("empty node: childIdxFor(42) = %d, want 0", got)
	}
}

// separators are FULL keys: with duplicate values, the RecordID decides the side
func TestInternalChildIdxForDuplicateValues(t *testing.T) {
	n := initInternalNode(storageLayer.NewPage(), 4)
	n.setChildAt(0, 7)
	sep := EncodeIntKey(30, storageLayer.RecordID{PageId: 5, SlotNumber: 4})
	n.insertEntryAt(0, sep, 12) // [7 | (30,{5,4}) | 12]

	tests := []struct {
		rid  storageLayer.RecordID
		want int
	}{
		{storageLayer.RecordID{PageId: 5, SlotNumber: 3}, 0}, // just before the separator
		{storageLayer.RecordID{PageId: 5, SlotNumber: 4}, 1}, // the separator itself
		{storageLayer.RecordID{PageId: 5, SlotNumber: 5}, 1}, // just after
		{storageLayer.RecordID{PageId: 2, SlotNumber: 9}, 0}, // lower page id
	}
	for _, tt := range tests {
		if got := n.childIdxFor(EncodeIntKey(30, tt.rid)); got != tt.want {
			t.Errorf("childIdxFor((30, %v)) = %d, want %d", tt.rid, got, tt.want)
		}
	}
}

func TestInternalFull(t *testing.T) {
	n := newTestInternal(t, 3) // 2 keys, room for 1 more

	if n.isFull() {
		t.Fatalf("isFull = true with 2 of 3 keys")
	}
	n.insertEntryAt(2, testKey(70), 31)
	if !n.isFull() {
		t.Fatalf("isFull = false with 3 of 3 keys")
	}

	mustPanic(t, "insertEntryAt on a full node", func() { n.insertEntryAt(0, testKey(1), 99) })
	mustPanic(t, "insertEntryAt at -1", func() { newTestInternal(t, 4).insertEntryAt(-1, testKey(1), 99) })
	mustPanic(t, "insertEntryAt past the end", func() { newTestInternal(t, 4).insertEntryAt(3, testKey(1), 99) })
}

// keyAt must return a copy: later shifts must not change a key the caller holds
func TestInternalKeyAtReturnsCopy(t *testing.T) {
	n := newTestInternal(t, 4)

	held := n.keyAt(0) // 30
	n.insertEntryAt(0, testKey(10), 4)

	if !bytes.Equal(held, testKey(30)) {
		t.Errorf("held key changed after insert: got %x, want %x", held, testKey(30))
	}
}

// bytes 8-15 belong to the WAL; node code must never touch them
func TestInternalKeepsLSN(t *testing.T) {
	p := storageLayer.NewPage()
	p.SetLSN(12345)

	n := initInternalNode(p, 4)
	n.setChildAt(0, 7)
	n.insertEntryAt(0, testKey(30), 12)
	n.insertEntryAt(0, testKey(10), 4)
	n.setKeyAt(1, testKey(35))

	if p.LSN() != 12345 {
		t.Errorf("LSN = %d after node operations, want 12345", p.LSN())
	}
}

// the middle key is PUSHED UP: it ends up in neither half
func TestInternalMoveUpperHalfTo(t *testing.T) {
	tests := []struct {
		name       string
		children   []uint16
		keys       []int64
		wantPushUp int64
		wantLeftC  []uint16
		wantLeftK  []int64
		wantRightC []uint16
		wantRightK []int64
	}{
		{
			// [A |10 B |20 C |30 D]  ->  [A |10 B]  up 20  [C |30 D]
			"odd", []uint16{1, 2, 3, 4}, []int64{10, 20, 30},
			20, []uint16{1, 2}, []int64{10}, []uint16{3, 4}, []int64{30},
		},
		{
			// [A |10 B |20 C |30 D |40 E]  ->  [A |10 B |20 C]  up 30  [D |40 E]
			"even", []uint16{1, 2, 3, 4, 5}, []int64{10, 20, 30, 40},
			30, []uint16{1, 2, 3}, []int64{10, 20}, []uint16{4, 5}, []int64{40},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			left := initInternalNode(storageLayer.NewPage(), len(tt.keys))
			left.setChildAt(0, tt.children[0])
			for j, k := range tt.keys {
				left.insertEntryAt(j, testKey(k), tt.children[j+1])
			}
			right := initInternalNode(storageLayer.NewPage(), len(tt.keys))

			pushUp := left.moveUpperHalfTo(right)

			if v, _ := DecodeIntKey(pushUp); v != tt.wantPushUp {
				t.Errorf("pushUp = %d, want %d", v, tt.wantPushUp)
			}
			lc, lk := internalContents(left)
			rc, rk := internalContents(right)
			if !reflect.DeepEqual(lc, tt.wantLeftC) || !reflect.DeepEqual(lk, tt.wantLeftK) {
				t.Errorf("left = children %v keys %v, want %v %v", lc, lk, tt.wantLeftC, tt.wantLeftK)
			}
			if !reflect.DeepEqual(rc, tt.wantRightC) || !reflect.DeepEqual(rk, tt.wantRightK) {
				t.Errorf("right = children %v keys %v, want %v %v", rc, rk, tt.wantRightC, tt.wantRightK)
			}
		})
	}
}
