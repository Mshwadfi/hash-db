package index

import (
	"errors"
	"math/rand"
	"mydb/src/storageLayer"
	"path/filepath"
	"reflect"
	"sort"
	"testing"
)

// ----------------------------- helpers ----------------------------- //

type testTree struct {
	tree *BPlusTree
	bm   *storageLayer.BufferManager
	dm   *storageLayer.DiskManager
	path string
}

// newTestTree builds a tree on a fresh file in a temp dir.
// a split pins up to 3 pages at once, so poolSize must be >= 3.
func newTestTree(t *testing.T, leafMax, internalMax int, poolSize uint16) *testTree {
	t.Helper()
	path := filepath.Join(t.TempDir(), "index.db")
	dm, err := storageLayer.OpenDiskManager(path)
	if err != nil {
		t.Fatal(err)
	}
	bm, err := storageLayer.NewBufferManager(poolSize, dm)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := NewBPlusTree(bm, leafMax, internalMax)
	if err != nil {
		t.Fatal(err)
	}
	return &testTree{tree: tree, bm: bm, dm: dm, path: path}
}

func mustInsert(t *testing.T, tree *BPlusTree, values ...int64) {
	t.Helper()
	for _, v := range values {
		if err := tree.Insert(testKey(v)); err != nil {
			t.Fatalf("Insert(%d): %v", v, err)
		}
	}
}

func mustContain(t *testing.T, tree *BPlusTree, v int64, want bool) {
	t.Helper()
	got, err := tree.Contains(testKey(v))
	if err != nil {
		t.Fatalf("Contains(%d): %v", v, err)
	}
	if got != want {
		t.Errorf("Contains(%d) = %v, want %v", v, got, want)
	}
}

// leafChain walks down child0 to the leftmost leaf, then follows nextLeaf
// to the end, returning every value in the order the chain gives them.
// if splits linked the leaves correctly this is every key, sorted.
func leafChain(t *testing.T, tree *BPlusTree) []int64 {
	t.Helper()
	bm := tree.bm

	id := tree.rootPageId
	for {
		page, err := bm.FetchPage(id)
		if err != nil {
			t.Fatal(err)
		}
		if isLeaf(page) {
			bm.UnPinPage(id, false)
			break
		}
		child := internalFromPage(page, tree.internalMaxKeys).childAt(0)
		bm.UnPinPage(id, false)
		id = child
	}

	var values []int64
	for id != storageLayer.NoNextPageId {
		page, err := bm.FetchPage(id)
		if err != nil {
			t.Fatal(err)
		}
		leaf := leafFromPage(page, tree.leafMaxKeys)
		for i := 0; i < leaf.numKeys(); i++ {
			v, _ := DecodeIntKey(leaf.keyAt(i))
			values = append(values, v)
		}
		next := leaf.nextNode()
		bm.UnPinPage(id, false)
		id = next
	}
	return values
}

// rootInfo reads the root page: is it a leaf, and its key values
func rootInfo(t *testing.T, tree *BPlusTree) (leaf bool, keys []int64) {
	t.Helper()
	page, err := tree.bm.FetchPage(tree.rootPageId)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.bm.UnPinPage(tree.rootPageId, false)

	if isLeaf(page) {
		return true, nil
	}
	root := internalFromPage(page, tree.internalMaxKeys)
	for j := 0; j < root.numKeys(); j++ {
		v, _ := DecodeIntKey(root.keyAt(j))
		keys = append(keys, v)
	}
	return false, keys
}

func seq(from, to int64) []int64 {
	var out []int64
	for v := from; v <= to; v++ {
		out = append(out, v)
	}
	return out
}

// internalKeys reads the separator values of an internal page
func internalKeys(t *testing.T, tree *BPlusTree, id uint16) []int64 {
	t.Helper()
	page, err := tree.bm.FetchPage(id)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.bm.UnPinPage(id, false)
	n := internalFromPage(page, tree.internalMaxKeys)
	var keys []int64
	for j := 0; j < n.numKeys(); j++ {
		v, _ := DecodeIntKey(n.keyAt(j))
		keys = append(keys, v)
	}
	return keys
}

// checkInvariants walks the whole tree and fails the test if a B+tree rule is broken:
//
//  1. keys inside every node strictly increase
//  2. every key in a subtree lies in the range its parent gives it: [lo, hi)
//  3. all leaves are at the same depth
//  4. the leaf chain visits exactly the tree's leaves, left to right, then ends
//
// it returns the height (1 = the root is a leaf).
func checkInvariants(t *testing.T, tree *BPlusTree) int {
	t.Helper()
	var leaves []uint16
	leafDepth := 0

	inRange := func(k, lo, hi Key) bool {
		return (lo == nil || k.Compare(lo) >= 0) && (hi == nil || k.Compare(hi) < 0)
	}

	var walk func(id uint16, lo, hi Key, depth int)
	walk = func(id uint16, lo, hi Key, depth int) {
		page, err := tree.bm.FetchPage(id)
		if err != nil {
			t.Fatal(err)
		}

		// read everything we need, then unpin BEFORE recursing,
		// so the walk never holds more than one pin
		var keys []Key
		var children []uint16
		leaf := isLeaf(page)
		if leaf {
			l := leafFromPage(page, tree.leafMaxKeys)
			for i := 0; i < l.numKeys(); i++ {
				keys = append(keys, l.keyAt(i))
			}
		} else {
			n := internalFromPage(page, tree.internalMaxKeys)
			for j := 0; j < n.numKeys(); j++ {
				keys = append(keys, n.keyAt(j))
			}
			for j := 0; j <= n.numKeys(); j++ {
				children = append(children, n.childAt(j))
			}
		}
		tree.bm.UnPinPage(id, false)

		for i, k := range keys {
			if i > 0 && keys[i-1].Compare(k) >= 0 {
				t.Fatalf("page %d: keys not strictly increasing at position %d", id, i)
			}
			if !inRange(k, lo, hi) {
				v, _ := DecodeIntKey(k)
				t.Fatalf("page %d: key %d is outside the range its parent gives it", id, v)
			}
		}

		if leaf {
			if leafDepth == 0 {
				leafDepth = depth
			} else if depth != leafDepth {
				t.Fatalf("leaf page %d at depth %d, other leaves at depth %d", id, depth, leafDepth)
			}
			leaves = append(leaves, id)
			return
		}

		for j, child := range children {
			childLo, childHi := lo, hi
			if j > 0 {
				childLo = keys[j-1]
			}
			if j < len(keys) {
				childHi = keys[j]
			}
			walk(child, childLo, childHi, depth+1)
		}
	}
	walk(tree.rootPageId, nil, nil, 1)

	// the chain must list the same leaves in the same order
	id := leaves[0]
	for i := 0; ; i++ {
		if i >= len(leaves) {
			t.Fatalf("leaf chain is longer than the tree's %d leaves", len(leaves))
		}
		if id != leaves[i] {
			t.Fatalf("leaf chain step %d is page %d, the tree's leaf %d is page %d", i, id, i, leaves[i])
		}
		page, err := tree.bm.FetchPage(id)
		if err != nil {
			t.Fatal(err)
		}
		next := leafFromPage(page, tree.leafMaxKeys).nextNode()
		tree.bm.UnPinPage(id, false)
		if next == storageLayer.NoNextPageId {
			if i != len(leaves)-1 {
				t.Fatalf("leaf chain ends after %d of %d leaves", i+1, len(leaves))
			}
			break
		}
		id = next
	}
	return leafDepth
}

// ------------------------------ tests ------------------------------ //

// no split: everything fits in the root leaf
func TestTreeInsertSingleLeaf(t *testing.T) {
	tt := newTestTree(t, 4, 3, 8)
	mustInsert(t, tt.tree, 30, 10, 40, 20)

	for _, v := range []int64{10, 20, 30, 40} {
		mustContain(t, tt.tree, v, true)
	}
	for _, v := range []int64{5, 25, 50} {
		mustContain(t, tt.tree, v, false)
	}
	if isLeafRoot, _ := rootInfo(t, tt.tree); !isLeafRoot {
		t.Errorf("root became internal without a split")
	}
}

// the 5th key splits the root leaf: the root page id stays, the page becomes internal
func TestTreeRootSplit(t *testing.T) {
	tt := newTestTree(t, 4, 3, 8)
	rootBefore := tt.tree.RootPageId()

	mustInsert(t, tt.tree, 10, 20, 30, 40, 25)

	if tt.tree.RootPageId() != rootBefore {
		t.Fatalf("root page id changed: %d -> %d", rootBefore, tt.tree.RootPageId())
	}
	isLeafRoot, keys := rootInfo(t, tt.tree)
	if isLeafRoot {
		t.Fatalf("root is still a leaf after the split")
	}
	if !reflect.DeepEqual(keys, []int64{30}) {
		t.Errorf("root separators = %v, want [30]", keys)
	}
	if chain := leafChain(t, tt.tree); !reflect.DeepEqual(chain, []int64{10, 20, 25, 30, 40}) {
		t.Errorf("leaf chain = %v, want [10 20 25 30 40]", chain)
	}
	for _, v := range []int64{10, 20, 25, 30, 40} {
		mustContain(t, tt.tree, v, true)
	}
}

// ascending inserts: each split copies the new right leaf's first key up
//
//	1..4 fill the root; 5 splits it (sep 3); 7 splits (sep 5); 9 splits (sep 7)
func TestTreeLeafSplitsBelowRoot(t *testing.T) {
	tt := newTestTree(t, 4, 3, 8)
	mustInsert(t, tt.tree, seq(1, 10)...)

	_, keys := rootInfo(t, tt.tree)
	if !reflect.DeepEqual(keys, []int64{3, 5, 7}) {
		t.Errorf("root separators = %v, want [3 5 7]", keys)
	}
	if chain := leafChain(t, tt.tree); !reflect.DeepEqual(chain, seq(1, 10)) {
		t.Errorf("leaf chain = %v, want 1..10", chain)
	}
	for v := int64(0); v <= 11; v++ {
		mustContain(t, tt.tree, v, v >= 1 && v <= 10)
	}
}

// the 11th key fills the root (3 of 3 separators), so the root itself splits:
// the middle separator 5 is PUSHED UP into a new root level.
//
//	before:            [ L1 | 3 | L2 | 5 | L3 | 7 | L4 ]        L4 = [7 8 9 10]
//	insert 11:         L4 -> [7 8] + [9 10 11], sep 9 for the full root
//	split the root:    left [ L1 | 3 | L2 ]   up: 5   right [ L3 | 7 | L4 | 9 | L5 ]
//	growRoot:          root = [ left | 5 | right ]   (same root page id)
func TestTreeInternalSplitGrowsRoot(t *testing.T) {
	tt := newTestTree(t, 4, 3, 8)
	rootBefore := tt.tree.RootPageId()
	mustInsert(t, tt.tree, seq(1, 11)...)

	if tt.tree.RootPageId() != rootBefore {
		t.Fatalf("root page id changed: %d -> %d", rootBefore, tt.tree.RootPageId())
	}
	if h := checkInvariants(t, tt.tree); h != 3 {
		t.Fatalf("height = %d, want 3", h)
	}

	_, rootKeys := rootInfo(t, tt.tree)
	if !reflect.DeepEqual(rootKeys, []int64{5}) {
		t.Fatalf("root separators = %v, want [5] (the pushed-up middle key)", rootKeys)
	}

	page, _ := tt.bm.FetchPage(tt.tree.RootPageId())
	root := internalFromPage(page, 3)
	leftId, rightId := root.childAt(0), root.childAt(1)
	tt.bm.UnPinPage(tt.tree.RootPageId(), false)

	if got := internalKeys(t, tt.tree, leftId); !reflect.DeepEqual(got, []int64{3}) {
		t.Errorf("left internal keys = %v, want [3]", got)
	}
	// 5 must be in NEITHER half: it was pushed up, not copied
	if got := internalKeys(t, tt.tree, rightId); !reflect.DeepEqual(got, []int64{7, 9}) {
		t.Errorf("right internal keys = %v, want [7 9]", got)
	}

	if chain := leafChain(t, tt.tree); !reflect.DeepEqual(chain, seq(1, 11)) {
		t.Errorf("leaf chain = %v, want 1..11", chain)
	}
	for v := int64(0); v <= 12; v++ {
		mustContain(t, tt.tree, v, v >= 1 && v <= 11)
	}
}

// with tiny nodes, a few hundred keys build a tree 5+ levels deep.
// ascending, descending and shuffled orders split different nodes in different places.
func TestTreeManyLevels(t *testing.T) {
	const n = 600
	shuffled := seq(1, n)
	rand.New(rand.NewSource(7)).Shuffle(len(shuffled), func(i, j int) {
		shuffled[i], shuffled[j] = shuffled[j], shuffled[i]
	})
	descending := seq(1, n)
	sort.Slice(descending, func(i, j int) bool { return descending[i] > descending[j] })

	orders := map[string][]int64{"ascending": seq(1, n), "descending": descending, "shuffled": shuffled}

	for name, order := range orders {
		t.Run(name, func(t *testing.T) {
			tt := newTestTree(t, 4, 3, 1024)
			for i, v := range order {
				mustInsert(t, tt.tree, v)
				if i%50 == 0 {
					checkInvariants(t, tt.tree)
				}
			}

			h := checkInvariants(t, tt.tree)
			if h < 5 {
				t.Errorf("height = %d, expected at least 5 levels with leafMax 4, internalMax 3", h)
			}
			if chain := leafChain(t, tt.tree); !reflect.DeepEqual(chain, seq(1, n)) {
				t.Errorf("leaf chain is not 1..%d", n)
			}
			for v := int64(0); v <= n+1; v++ {
				mustContain(t, tt.tree, v, v >= 1 && v <= n)
			}
		})
	}
}

// a duplicate must be rejected before any split happens
func TestTreeDuplicateIntoFullLeafDoesNotSplit(t *testing.T) {
	tt := newTestTree(t, 4, 3, 8)
	mustInsert(t, tt.tree, 10, 20, 30, 40) // full root leaf

	if err := tt.tree.Insert(testKey(20)); !errors.Is(err, ErrDuplicateKey) {
		t.Fatalf("Insert(20) again = %v, want ErrDuplicateKey", err)
	}
	if isLeafRoot, _ := rootInfo(t, tt.tree); !isLeafRoot {
		t.Errorf("a duplicate insert split the root")
	}
}

// random inserts and deletes, compared after every step with a plain map.
// tiny nodes force leaf splits, internal splits and root growth.
func TestTreeRandomAgainstModel(t *testing.T) {
	tt := newTestTree(t, 4, 3, 1024) // big pool: no evictions, so no fsync per step
	model := map[int64]bool{}
	r := rand.New(rand.NewSource(42))

	for step := 0; step < 3000; step++ {
		v := int64(r.Intn(400))
		if r.Intn(3) > 0 { // 2/3 inserts
			err := tt.tree.Insert(testKey(v))
			switch {
			case model[v] && !errors.Is(err, ErrDuplicateKey):
				t.Fatalf("step %d: Insert(%d) of a present key = %v, want ErrDuplicateKey", step, v, err)
			case !model[v] && err != nil:
				t.Fatalf("step %d: Insert(%d) = %v", step, v, err)
			}
			model[v] = true
		} else {
			err := tt.tree.Delete(testKey(v))
			if model[v] && err != nil {
				t.Fatalf("step %d: Delete(%d) = %v", step, v, err)
			}
			if !model[v] && !errors.Is(err, ErrKeyNotFound) {
				t.Fatalf("step %d: Delete(%d) of a missing key = %v, want ErrKeyNotFound", step, v, err)
			}
			delete(model, v)
		}

		for _, c := range []int64{v - 1, v, v + 1} {
			got, err := tt.tree.Contains(testKey(c))
			if err != nil || got != model[c] {
				t.Fatalf("step %d: Contains(%d) = %v, %v; want %v", step, c, got, err, model[c])
			}
		}
		if step%250 == 0 {
			checkInvariants(t, tt.tree)
		}
	}
	checkInvariants(t, tt.tree)

	var want []int64
	for v := range model {
		want = append(want, v)
	}
	sort.Slice(want, func(i, j int) bool { return want[i] < want[j] })
	if chain := leafChain(t, tt.tree); !reflect.DeepEqual(chain, want) {
		t.Errorf("leaf chain does not match the model (%d vs %d keys)", len(chain), len(want))
	}
}

// every path through Insert/Delete/Contains, including the error paths,
// must unpin what it pinned. with a 3-frame pool, one leaked pin means
// 3 new pinned pages can no longer fit.
func TestTreePinsBalanced(t *testing.T) {
	tt := newTestTree(t, 4, 3, 3)

	mustInsert(t, tt.tree, seq(1, 60)...) // leaf splits, internal splits, root growth
	tt.tree.Insert(testKey(5))            // ErrDuplicateKey
	tt.tree.Delete(testKey(99))           // ErrKeyNotFound
	tt.tree.Delete(testKey(4))            // success
	tt.tree.Contains(testKey(3))          // read
	tt.tree.Contains(testKey(42))         // read, missing

	for i := 0; i < 3; i++ {
		if _, _, err := tt.bm.NewPage(); err != nil {
			t.Fatalf("NewPage #%d: %v (a tree page is still pinned)", i+1, err)
		}
	}
}

// a multi-level tree must come back from disk through its root page id
func TestTreeSurvivesRestart(t *testing.T) {
	tt := newTestTree(t, 4, 3, 64)
	keys := seq(1, 200)
	rand.New(rand.NewSource(3)).Shuffle(len(keys), func(i, j int) { keys[i], keys[j] = keys[j], keys[i] })
	mustInsert(t, tt.tree, keys...)
	root := tt.tree.RootPageId()

	if err := tt.bm.FlushAll(); err != nil {
		t.Fatal(err)
	}
	if err := tt.dm.Close(); err != nil {
		t.Fatal(err)
	}

	dm, err := storageLayer.OpenDiskManager(tt.path)
	if err != nil {
		t.Fatal(err)
	}
	defer dm.Close()
	bm, err := storageLayer.NewBufferManager(8, dm) // small: most pages come from disk
	if err != nil {
		t.Fatal(err)
	}
	reopened := OpenBPlusTree(bm, root, 4, 3)

	checkInvariants(t, reopened)
	for v := int64(1); v <= 200; v++ {
		mustContain(t, reopened, v, true)
	}
	if chain := leafChain(t, reopened); !reflect.DeepEqual(chain, seq(1, 200)) {
		t.Errorf("leaf chain after restart is not 1..200")
	}
	mustInsert(t, reopened, 201, 0) // and it keeps working after reopening
}
