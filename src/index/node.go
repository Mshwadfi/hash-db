package index

import (
	"mydb/src/storageLayer"
)

// leaf node page follows this structure
// Header layout shared by leaf and internal nodes (16 bytes):
//
//	0      nodeType  (u8)
//	1      unused
//	2-3    numKeys   (u16, little-endian)
//	4-5    unused
//	6-7    nextLeaf  (u16, leaf only)
//	8-15   LSN
// // unused space at 5-7, thats cuz LSN at slotted page is at 8-15 and the wal
// in this case will write lsn on these bytes whatever its a slotted page layout or indexed page layout
// so we prefere having unused space over handling this in 2 ways

const (
	offsetType     = 0
	offsetNumKeys  = 2
	offsetNextLeaf = 6
	nodeHeaderSize = 16
)

const (
	typeLeafNode     = 1
	typeInternalNode = 2
)

func isLeaf(p *storageLayer.Page) bool {
	typ := p.Data[offsetType]
	return typ == typeLeafNode
}
