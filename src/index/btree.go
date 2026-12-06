package index

import (
	"errors"
	"mydb/src/storageLayer"
)

var (
	ErrKeyNotFound  = errors.New("index: key not found")
	ErrDuplicateKey = errors.New("index: key already exists")
	ErrNodeFull     = errors.New("index: node is full (implement split so this should never happen)")
)

type BPlusTree struct {
	bm          *storageLayer.BufferManager
	rootPageId  uint16
	leafMaxKeys int
}

// -----------------constructor------------------//
func NewBPlusTree(bm *storageLayer.BufferManager, leafMaxKeys int) *BPlusTree {
	if leafMaxKeys <= 0 || leafMaxKeys > maxNumKeys {
		panic("invalid leafMaxKeys")
	}
	pageId, rootPage, err := bm.NewPage()
	if err != nil {
		panic("failed to create new page")
	}
	initLeafNode(rootPage, leafMaxKeys)
	bm.UnPinPage(pageId, true)
	return &BPlusTree{
		bm:          bm,
		rootPageId:  pageId,
		leafMaxKeys: leafMaxKeys,
	}
}

func OpenBPlusTree(bm *storageLayer.BufferManager, rootPageId uint16, leafMaxKeys int) *BPlusTree {
	if leafMaxKeys <= 0 || leafMaxKeys > maxNumKeys {
		panic("invalid leafMaxKeys")
	}
	return &BPlusTree{
		bm:          bm,
		rootPageId:  rootPageId,
		leafMaxKeys: leafMaxKeys,
	}
}

//-----------------Tree methods------------------//

func (t *BPlusTree) RootPageId() uint16 {
	return t.rootPageId
}

func (t *BPlusTree) FindLeafNode(k Key) (uint16, *leafNode, error) {
	id := t.rootPageId
	page, err := t.bm.FetchPage(t.rootPageId)
	if err != nil {
		return 0, nil, err
	}

	if !isLeaf(page) {
		panic("root page is not a leaf node")
	}

	return id, leafFromPage(page, t.leafMaxKeys), nil
}

func (t *BPlusTree) Contains(k Key) (bool, error) {
	pageId, leaf, err := t.FindLeafNode(k)
	if err != nil {
		return false, err
	}
	defer t.bm.UnPinPage(pageId, false)
	_, found := leaf.search(k)
	return found, nil
}

func (t *BPlusTree) Insert(k Key) error {
	pageId, leaf, err := t.FindLeafNode(k)
	if err != nil {
		return err
	}
	defer t.bm.UnPinPage(pageId, true)

	if leaf.numKeys() >= leaf.maxKeys {
		return ErrNodeFull
	}

	i, found := leaf.search(k)
	if found {
		return ErrDuplicateKey
	}

	leaf.InsertAt(i, k)
	return nil
}

func (t *BPlusTree) Delete(k Key) error {
	pageId, leaf, err := t.FindLeafNode(k)
	if err != nil {
		return err
	}
	defer t.bm.UnPinPage(pageId, true)

	i, found := leaf.search(k)
	if !found {
		return ErrKeyNotFound
	}

	leaf.RemoveAt(i)
	return nil
}
