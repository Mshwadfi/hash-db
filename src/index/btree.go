package index

import (
	"errors"
	"mydb/src/storageLayer"
)

var (
	ErrKeyNotFound  = errors.New("index: key not found")
	ErrDuplicateKey = errors.New("index: key already exists")
)

type BPlusTree struct {
	bm              *storageLayer.BufferManager
	rootPageId      uint16 // never changes after NewBPlusTree (see growRoot)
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

	// full leaf: split it, put k in the correct half, then hand (sep, right)
	//    to the level above. if the leaf is the root, path is empty and
	//    insertIntoParent goes straight to growRoot.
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

// splitInternal splits a full, pinned internal node around its middle key.
// returns the pushed-up key and the new right node, STILL PINNED:
// the caller must unpin rightId.
func (t *BPlusTree) splitInternal(node *internalNode) (pushUp Key, right *internalNode, rightId uint16, err error) {
	rightId, rightPage, err := t.bm.NewPage()
	if err != nil {
		return nil, nil, 0, err
	}
	right = initInternalNode(rightPage, t.internalMaxKeys)

	pushUp = node.moveUpperHalfTo(right)
	return pushUp, right, rightId, nil
}

// insertIntoHalf puts k into the half of a fresh leaf split it belongs to.
// keys < sep stay left, keys >= sep go right.
func insertIntoHalf(left, right *leafNode, sep, k Key) {
	target := left
	if k.Compare(sep) >= 0 {
		target = right
	}
	i, _ := target.search(k) // search again: positions changed with the split
	target.InsertAt(i, k)
}

// walt the path and splits until found a node with room to insert the new entry. if the root is split,
//
//	growRoot is called.
func (t *BPlusTree) insertIntoParent(path []pathEntry, sep Key, rightId uint16) error {
	for level := len(path) - 1; level >= 0; level-- {
		p := path[level]

		page, err := t.bm.FetchPage(p.pageId) // re-fetch: never reuse a view from the way down
		if err != nil {
			return err
		}
		node := internalFromPage(page, t.internalMaxKeys)

		// room: the incoming entry goes right after the child we came through
		if !node.isFull() {
			node.insertEntryAt(p.childIdx, sep, rightId)
			return t.bm.UnPinPage(p.pageId, true)
		}

		// full: split this node first
		pushUp, newRight, newRightId, err := t.splitInternal(node)
		if err != nil {
			t.bm.UnPinPage(p.pageId, false)
			return err
		}

		// put the entry in its half
		target := node
		if sep.Compare(pushUp) >= 0 {
			target = newRight
		}
		target.insertEntryAt(target.childIdxFor(sep), sep, rightId)

		t.bm.UnPinPage(p.pageId, true)
		t.bm.UnPinPage(newRightId, true)

		// pass the split result to the next level up
		sep, rightId = pushUp, newRightId
	}

	// if we reach here then all the path were full and we split the root,
	//  so growRoot is called to create a new root.
	return t.growRoot(sep, rightId)
}

// aftwe root split this rebalances the tree
func (t *BPlusTree) growRoot(sep Key, rightId uint16) error {
	rootPage, err := t.bm.FetchPage(t.rootPageId)
	if err != nil {
		return err
	}

	leftId, leftPage, err := t.bm.NewPage()
	if err != nil {
		t.bm.UnPinPage(t.rootPageId, false)
		return err
	}

	// everything except bytes 8-15: the LSN belongs to each page, not to its contents
	copy(leftPage.Data[0:8], rootPage.Data[0:8])
	copy(leftPage.Data[16:], rootPage.Data[16:])

	newRoot := initInternalNode(rootPage, t.internalMaxKeys)
	newRoot.setChildAt(0, leftId)
	newRoot.insertEntryAt(0, sep, rightId)

	t.bm.UnPinPage(leftId, true)
	return t.bm.UnPinPage(t.rootPageId, true)
}
