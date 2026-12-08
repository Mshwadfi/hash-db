package index

import (
	"errors"
	"mydb/src/storageLayer"
)

var (
	ErrKeyNotFound  = errors.New("index: key not found")
	ErrDuplicateKey = errors.New("index: key already exists")
	ErrNodeFull     = errors.New("index: internal node is full (internal splits come in step 5)")
)

type BPlusTree struct {
	bm              *storageLayer.BufferManager
	rootPageId      uint16 // never changes after NewBPlusTree (see splitRootLeaf)
	leafMaxKeys     int
	internalMaxKeys int
}

type pathEntry struct {
	pageId   uint16 // the internal node
	childIdx int    // which of its children we followed
}

// -----------------constructor------------------//

func NewBPlusTree(bm *storageLayer.BufferManager, leafMaxKeys, internalMaxKeys int) (*BPlusTree, error) {
	checkMaxKeys(leafMaxKeys, internalMaxKeys)

	pageId, rootPage, err := bm.NewPage()
	if err != nil {
		return nil, err
	}
	initLeafNode(rootPage, leafMaxKeys)
	if err := bm.UnPinPage(pageId, true); err != nil {
		return nil, err
	}

	return &BPlusTree{
		bm:              bm,
		rootPageId:      pageId,
		leafMaxKeys:     leafMaxKeys,
		internalMaxKeys: internalMaxKeys,
	}, nil
}

func OpenBPlusTree(bm *storageLayer.BufferManager, rootPageId uint16, leafMaxKeys, internalMaxKeys int) *BPlusTree {
	checkMaxKeys(leafMaxKeys, internalMaxKeys)
	return &BPlusTree{
		bm:              bm,
		rootPageId:      rootPageId,
		leafMaxKeys:     leafMaxKeys,
		internalMaxKeys: internalMaxKeys,
	}
}

func checkMaxKeys(leafMaxKeys, internalMaxKeys int) {
	if leafMaxKeys <= 0 || leafMaxKeys > maxNumKeys {
		panic("invalid leafMaxKeys")
	}
	if internalMaxKeys <= 0 || internalMaxKeys > maxInternalKeys {
		panic("invalid internalMaxKeys")
	}
}

//-----------------Tree methods------------------//

func (t *BPlusTree) RootPageId() uint16 {
	return t.rootPageId
}

// findLeaf walks from the root down to the leaf where k belongs.
// the returned leaf is STILL PINNED: the caller must unpin leafId exactly once.
func (t *BPlusTree) findLeaf(k Key) (leafId uint16, leaf *leafNode, path []pathEntry, err error) {
	id := t.rootPageId

	for {
		page, err := t.bm.FetchPage(id)
		if err != nil {
			return 0, nil, nil, err
		}

		if isLeaf(page) {
			return id, leafFromPage(page, t.leafMaxKeys), path, nil
		}

		internal := internalFromPage(page, t.internalMaxKeys)
		childIdx := internal.childIdxFor(k)
		childId := internal.childAt(childIdx) // read BEFORE unpinning

		path = append(path, pathEntry{pageId: id, childIdx: childIdx})

		if err := t.bm.UnPinPage(id, false); err != nil {
			return 0, nil, nil, err
		}
		id = childId
	}
}

func (t *BPlusTree) Contains(k Key) (bool, error) {
	leafId, leaf, _, err := t.findLeaf(k)
	if err != nil {
		return false, err
	}
	_, found := leaf.search(k)
	return found, t.bm.UnPinPage(leafId, false)
}

func (t *BPlusTree) Insert(k Key) error {
	leafId, leaf, path, err := t.findLeaf(k)
	if err != nil {
		return err
	}

	i, found := leaf.search(k)
	if found {
		t.bm.UnPinPage(leafId, false)
		return ErrDuplicateKey
	}

	if !leaf.IsFull() {
		leaf.InsertAt(i, k)
		return t.bm.UnPinPage(leafId, true)
	}

	if leafId == t.rootPageId {
		err := t.splitRootLeaf(leaf, k)
		if unpinErr := t.bm.UnPinPage(leafId, true); err == nil {
			err = unpinErr
		}
		return err
	}

	parentFull, err := t.parentIsFull(path)
	if err != nil || parentFull {
		t.bm.UnPinPage(leafId, false)
		if err != nil {
			return err
		}
		return ErrNodeFull
	}

	sep, right, rightId, err := t.splitLeaf(leaf)
	if err != nil {
		t.bm.UnPinPage(leafId, false)
		return err
	}

	insertIntoHalf(leaf, right, sep, k)

	t.bm.UnPinPage(leafId, true)
	t.bm.UnPinPage(rightId, true)

	return t.insertIntoParent(path, sep, rightId)
}

func (t *BPlusTree) Delete(k Key) error {
	leafId, leaf, _, err := t.findLeaf(k)
	if err != nil {
		return err
	}

	i, found := leaf.search(k)
	if !found {
		t.bm.UnPinPage(leafId, false)
		return ErrKeyNotFound
	}

	leaf.RemoveAt(i)
	return t.bm.UnPinPage(leafId, true)
}

// ----------------------------- split ------------------------------ //

// splitLeaf moves the upper half of the full, pinned leaf into a new leaf.
// returns the separator (the new leaf's first key) and the new leaf,
// which is STILL PINNED: the caller must unpin rightId.
func (t *BPlusTree) splitLeaf(leaf *leafNode) (sep Key, right *leafNode, rightId uint16, err error) {
	rightId, rightPage, err := t.bm.NewPage()
	if err != nil {
		return nil, nil, 0, err
	}
	right = initLeafNode(rightPage, t.leafMaxKeys)

	leaf.moveUpperHalfTo(right)

	right.setNextNode(leaf.nextNode())
	leaf.setNextNode(rightId)

	return right.keyAt(0), right, rightId, nil
}

func insertIntoHalf(left, right *leafNode, sep, k Key) {
	target := left
	if k.Compare(sep) >= 0 {
		target = right
	}
	i, _ := target.search(k) // search again: positions changed with the split
	target.InsertAt(i, k)
}

// splitRootLeaf splits the root while it is still a leaf, keeping its page id.
// the b tree root page id has to stay the same so we restructre the tree here.
//
//	before: root R = [10 20 30 40] (full), insert 25
//	after:  R = internal [ L | 30 | N ]
//	        L = [10 20 25] -> N = [30 40]
func (t *BPlusTree) splitRootLeaf(root *leafNode, k Key) error {
	sep, right, rightId, err := t.splitLeaf(root)
	if err != nil {
		return err
	}

	leftId, leftPage, err := t.bm.NewPage()
	if err != nil {
		t.bm.UnPinPage(rightId, true)
		return err
	}
	left := initLeafNode(leftPage, t.leafMaxKeys)
	root.moveAllTo(left)
	left.setNextNode(rightId)

	insertIntoHalf(left, right, sep, k)

	// set left & right as children of the new root
	newRoot := initInternalNode(root.page, t.internalMaxKeys)
	newRoot.setChildAt(0, leftId)
	newRoot.insertEntryAt(0, sep, rightId)

	t.bm.UnPinPage(leftId, true)
	t.bm.UnPinPage(rightId, true)
	return nil
}

func (t *BPlusTree) parentIsFull(path []pathEntry) (bool, error) {
	p := path[len(path)-1]
	page, err := t.bm.FetchPage(p.pageId)
	if err != nil {
		return false, err
	}
	full := internalFromPage(page, t.internalMaxKeys).isFull()
	return full, t.bm.UnPinPage(p.pageId, false)
}

// insertIntoParent adds (sep, rightId) to the leaf's parent, right after the
// child we came down through: the new right page sits next to its left half.
//
//	parent [ 7 | 30 | 12 | 50 | 19 ], we came through child 1 (page 12),
//	12 split into 12 + 23 with sep 40:
//	insertEntryAt(1, 40, 23) -> [ 7 | 30 | 12 | 40 | 23 | 50 | 19 ]
func (t *BPlusTree) insertIntoParent(path []pathEntry, sep Key, rightId uint16) error {
	p := path[len(path)-1] // the LAST entry is the direct parent; path[0] is the root

	page, err := t.bm.FetchPage(p.pageId)
	if err != nil {
		return err
	}
	parent := internalFromPage(page, t.internalMaxKeys)

	if parent.isFull() {
		t.bm.UnPinPage(p.pageId, false)
		return ErrNodeFull
	}

	parent.insertEntryAt(p.childIdx, sep, rightId)
	return t.bm.UnPinPage(p.pageId, true)
}
