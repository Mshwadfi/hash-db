package index

import (
	"encoding/binary"
	"mydb/src/storageLayer"
)

const (
	maxNumKeys = (storageLayer.PageSize - nodeHeaderSize) / keySize
)

type leafNode struct {
	page    *storageLayer.Page
	maxKeys int
}

// -----------------constructor------------------//
func initLeafNode(p *storageLayer.Page, maxKeys int) *leafNode {
	if maxKeys <= 0 || maxKeys > maxNumKeys {
		panic("invalid maxKeys")
	}
	p.Data[offsetType] = typeLeafNode
	l := &leafNode{
		page:    p,
		maxKeys: maxKeys,
	}
	l.setNumKeys(0)
	l.setNextNode(storageLayer.NoNextPageId)
	return l
}

func leafFromPage(p *storageLayer.Page, maxKeys int) *leafNode {
	if !isLeaf(p) {
		panic("page is not a leaf node")
	}
	return &leafNode{
		page:    p,
		maxKeys: maxKeys,
	}
}

//-----------------header methods------------------//

func (l *leafNode) numKeys() int {
	return int(binary.LittleEndian.Uint16(l.page.Data[offsetNumKeys : offsetNumKeys+2]))
}

func (l *leafNode) setNumKeys(numKeys int) {
	binary.LittleEndian.PutUint16(l.page.Data[offsetNumKeys:offsetNumKeys+2], uint16(numKeys))
}

func (l *leafNode) nextNode() uint16 {
	return binary.LittleEndian.Uint16(l.page.Data[offsetNextLeaf : offsetNextLeaf+2])
}

func (l *leafNode) setNextNode(next uint16) {
	binary.LittleEndian.PutUint16(l.page.Data[offsetNextLeaf:offsetNextLeaf+2], next)
}

// ------------------keys--------------------//
func (l *leafNode) keyOffset(i int) int {
	return nodeHeaderSize + (i * keySize)
}

func (l *leafNode) keyAt(i int) Key {
	offset := l.keyOffset(i)
	k := make(Key, keySize)
	copy(k, l.page.Data[offset:offset+keySize])

	return k
}

func (l *leafNode) search(k Key) (int, bool) {
	for i := 0; i < l.numKeys(); i++ {
		res := l.keyAt(i).Compare(k)
		if res >= 0 {
			return i, res == 0
		}
	}
	return l.numKeys(), false
}

// insert key at index i, then shift all keys after i to the right by one
func (l *leafNode) InsertAt(i int, k Key) {
	if i < 0 || i > l.numKeys() {
		panic("index out of bounds")
	}
	if l.IsFull() {
		panic("cannot insert into a full node")
	}
	offset := l.keyOffset(i)
	copy(l.page.Data[offset+keySize:], l.page.Data[offset:])
	copy(l.page.Data[offset:], k)
	l.setNumKeys((l.numKeys() + 1))
}

// remove key at index i, then shift all keys after i to the left by one
func (l *leafNode) RemoveAt(i int) {
	if i < 0 || i >= l.numKeys() {
		panic("index out of bounds")
	}
	offset := l.keyOffset(i)
	copy(l.page.Data[offset:], l.page.Data[offset+keySize:])
	l.setNumKeys((l.numKeys() - 1))
}

// ---------------------------- capacity ---------------------------- //

func (l *leafNode) IsFull() bool {
	return l.numKeys() >= l.maxKeys
}

func (l *leafNode) IsUnderfull() bool {
	return l.numKeys() < (l.maxKeys+1)/2
}

// ----------------------------- split ------------------------------ //

// moveUpperHalfTo moves keys [mid, n) of a full leaf into the empty leaf r.
// after: l keeps [0, mid), r holds the old [mid, n), both sorted.
// only bytes move here, the tree fixes the next pointers and the parent.
func (l *leafNode) moveUpperHalfTo(r *leafNode) {
	if !l.IsFull() {
		panic("cannot split a non-full node")
	}
	if r.numKeys() != 0 {
		panic("moveUpperHalfTo: right leaf must be empty")
	}

	n := l.numKeys()
	mid := n / 2

	copy(r.page.Data[r.keyOffset(0):r.keyOffset(n-mid)], l.page.Data[l.keyOffset(mid):l.keyOffset(n)])

	r.setNumKeys(n - mid)
	l.setNumKeys(mid)
}

// moveAllTo moves every key of l into the empty leaf r, leaving l empty.
// used by the root split: the root's keys move out so the root page can become internal.
func (l *leafNode) moveAllTo(r *leafNode) {
	if r.numKeys() != 0 {
		panic("moveAllTo: right leaf must be empty")
	}

	n := l.numKeys()
	copy(r.page.Data[r.keyOffset(0):r.keyOffset(n)], l.page.Data[l.keyOffset(0):l.keyOffset(n)])

	r.setNumKeys(n)
	l.setNumKeys(0)
}
