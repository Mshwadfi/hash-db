package index

import (
	"encoding/binary"
	"mydb/src/storageLayer"
)

// internal node page follows this structure
// [header | child0(pageId) | key0 | child1(pageId) | key1 | ... | childN(pageId)]
// header 16 bytes, child pageId 2 bytes, key 12 bytes

type internalNode struct {
	page    *storageLayer.Page
	maxKeys int
}

const (
	childSize         = 2
	internalEntrySize = childSize + keySize
	childZerooffset   = nodeHeaderSize
	entryOffset       = childZerooffset + childSize
	maxInternalKeys   = (storageLayer.PageSize - nodeHeaderSize - childSize) / internalEntrySize
)

// -----------------constructor------------------//
func initInternalNode(p *storageLayer.Page, maxKeys int) *internalNode {
	if maxKeys <= 0 || maxKeys > maxInternalKeys {
		panic("invalid maxKeys")
	}
	p.Data[offsetType] = typeInternalNode
	n := &internalNode{
		page:    p,
		maxKeys: maxKeys,
	}
	n.setNumKeys(0)
	return n
}

func internalFromPage(p *storageLayer.Page, maxKeys int) *internalNode {
	if isLeaf(p) {
		panic("page is not an internal node")
	}
	return &internalNode{
		page:    p,
		maxKeys: maxKeys,
	}
}

//-----------------header methods------------------//

func (n *internalNode) numKeys() int {
	return int(binary.LittleEndian.Uint16(n.page.Data[offsetNumKeys : offsetNumKeys+2]))
}

func (n *internalNode) setNumKeys(numKeys int) {
	binary.LittleEndian.PutUint16(n.page.Data[offsetNumKeys:offsetNumKeys+2], uint16(numKeys))
}

// ------------------offsets--------------------//

func (n *internalNode) childOffset(i int) int {

	return childZerooffset + i*internalEntrySize
}

func (n *internalNode) entryOffset(i int) int {

	return entryOffset + i*internalEntrySize
}

func (n *internalNode) keyAt(i int) Key {
	offset := n.entryOffset(i)
	key := make(Key, keySize)
	copy(key, n.page.Data[offset:offset+keySize])
	return key
}

func (n *internalNode) childAt(i int) uint16 {
	offset := n.childOffset(i)
	if offset+childSize > len(n.page.Data) {
		panic("child offset out of bounds")
	}
	return binary.LittleEndian.Uint16(n.page.Data[offset : offset+childSize])
}

func (n *internalNode) setChildAt(i int, child uint16) {
	offset := n.childOffset(i)
	if offset+childSize > len(n.page.Data) {
		panic("child offset out of bounds")
	}
	binary.LittleEndian.PutUint16(n.page.Data[offset:offset+childSize], child)
}

func (n *internalNode) setKeyAt(i int, key Key) {
	offset := n.entryOffset(i)
	if offset+keySize > len(n.page.Data) {
		panic("key offset out of bounds")
	}
	copy(n.page.Data[offset:offset+keySize], key)
}

func (n *internalNode) childIdxFor(k Key) int {
	cnt := 0
	for i := 0; i < n.numKeys(); i++ {
		if n.keyAt(i).Compare(k) <= 0 {
			cnt++
		} else {
			break
		}
	}
	return cnt
}

func (n *internalNode) insertEntryAt(i int, key Key, child uint16) {
	if i < 0 || i > n.numKeys() {
		panic("invalid entry index")
	}
	if n.isFull() {
		panic("node is full")
	}

	dest := n.page.Data[n.entryOffset(i+1):]
	src := n.page.Data[n.entryOffset(i):]
	copy(dest, src) // Shift entries to the right
	n.setKeyAt(i, key)
	n.setChildAt(i+1, child)
	n.setNumKeys(n.numKeys() + 1)
}

// removeEntryAt removes key i and its right child i+1 (used by merges in step 7)
func (n *internalNode) removeEntryAt(i int) {
	if i < 0 || i >= n.numKeys() {
		panic("invalid entry index")
	}
	num := n.numKeys()
	// shift only the entries after i, one entry to the left
	copy(n.page.Data[n.entryOffset(i):n.entryOffset(num-1)], n.page.Data[n.entryOffset(i+1):n.entryOffset(num)])
	n.setNumKeys(num - 1)
}

func (n *internalNode) isFull() bool {
	return n.numKeys() >= n.maxKeys
}
