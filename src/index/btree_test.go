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

// step 4 limit: when the parent is full, Insert refuses BEFORE changing anything
func TestTreeErrNodeFullLeavesTreeIntact(t *testing.T) {
	tt := newTestTree(t, 4, 3, 8)
	mustInsert(t, tt.tree, seq(1, 10)...) // root now has 3 of 3 separators, last leaf [7 8 9 10]

	err := tt.tree.Insert(testKey(11)) // needs a split, the root has no room
	if !errors.Is(err, ErrNodeFull) {
		t.Fatalf("Insert(11) = %v, want ErrNodeFull", err)
	}
	if chain := leafChain(t, tt.tree); !reflect.DeepEqual(chain, seq(1, 10)) {
		t.Errorf("leaf chain after refused insert = %v, want 1..10", chain)
	}
	mustContain(t, tt.tree, 11, false)

	// keys that land in a leaf with room still work
	if err := tt.tree.Delete(testKey(2)); err != nil {
		t.Fatal(err)
	}
	mustInsert(t, tt.tree, 2)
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
// leafMax 4 forces many splits; a large internalMax keeps the root from filling.
func TestTreeRandomAgainstModel(t *testing.T) {
	tt := newTestTree(t, 4, maxInternalKeys, 512) // big pool: no evictions, so no fsync per step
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
	}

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

	mustInsert(t, tt.tree, seq(1, 10)...) // root split + leaf splits
	tt.tree.Insert(testKey(5))            // ErrDuplicateKey
	tt.tree.Insert(testKey(11))           // ErrNodeFull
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
	tt := newTestTree(t, 4, 3, 8)
	mustInsert(t, tt.tree, 7, 3, 9, 1, 10, 5, 2, 8, 4, 6)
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
	bm, err := storageLayer.NewBufferManager(8, dm)
	if err != nil {
		t.Fatal(err)
	}
	reopened := OpenBPlusTree(bm, root, 4, 3)

	for v := int64(1); v <= 10; v++ {
		mustContain(t, reopened, v, true)
	}
	if chain := leafChain(t, reopened); !reflect.DeepEqual(chain, seq(1, 10)) {
		t.Errorf("leaf chain after restart = %v, want 1..10", chain)
	}
}
