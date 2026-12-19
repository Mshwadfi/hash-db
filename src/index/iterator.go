package index

import (
	"fmt"
	"mydb/src/storageLayer"
)

type Op int

// we do not need != op as this is can use a full table scan
const (
	OpEqual Op = iota
	OpLessThan
	OpLessThanOrEqual
	OpGreaterThan
	OpGreaterThanOrEqual
)

// iterator of the b tree
type Iterator struct {
	tree            *BPlusTree
	leafPageId      uint16
	leafNode        *leafNode
	currentPos      int
	stopKey         Key
	isStopInclusive bool
	done            bool
}

// this returns an iterator starts at first k >= key
func (t *BPlusTree) Seek(start Key, stop Key, isStopInclusive bool) (*Iterator, error) {
	// implementation for seek
	leafPageId, leafNode, _, err := t.findLeaf(start)
	if err != nil {
		return nil, err
	}

	currentPos, _ := leafNode.search(start)
	return &Iterator{
		tree:            t,
		leafPageId:      leafPageId,
		leafNode:        leafNode,
		currentPos:      currentPos,
		stopKey:         stop,
		isStopInclusive: isStopInclusive,
	}, nil
}

// returns next key in order, used for range scan, returns ok = false if no more keys
func (it *Iterator) Next() (k Key, ok bool, err error) {
	// implementation for next
	for {
		if it.done {
			return nil, false, nil
		}
		if it.currentPos < it.leafNode.numKeys() {
			k := it.leafNode.keyAt(it.currentPos)
			if it.stopKey != nil {
				cmp := k.Compare(it.stopKey)
				if cmp > 0 || (cmp == 0 && !it.isStopInclusive) {
					return nil, false, it.Close() // every way out of the scan unpins
				}
			}
			it.currentPos++
			return k, true, nil
		}

		nextLeafId := it.leafNode.nextNode()
		if err := it.Close(); err != nil {
			return nil, false, err
		}

		if nextLeafId == storageLayer.NoNextPageId {
			return nil, false, nil // Close above already set done
		}

		nextLeafPage, err := it.tree.bm.FetchPage(nextLeafId)
		if err != nil {
			return nil, false, err
		}
		it.leafPageId = nextLeafId
		it.leafNode = leafFromPage(nextLeafPage, it.tree.leafMaxKeys) // it.leafNode is nil after Close
		it.currentPos = 0
		it.done = false
	}
}

func (it *Iterator) Close() error {
	it.done = true
	if it.leafNode == nil {
		return nil
	}
	it.leafNode = nil
	return it.tree.bm.UnPinPage(it.leafPageId, false)
}

// scanint returns an iterator over keys satisfy value op v
func (t *BPlusTree) ScanInt(v int64, op Op) (*Iterator, error) {
	switch op {
	case OpEqual:
		return t.Seek(IntLowerBound(v), IntUpperBound(v), true)
	case OpLessThan:
		return t.Seek(minKey, IntLowerBound(v), false)
	case OpLessThanOrEqual:
		return t.Seek(minKey, IntUpperBound(v), true)
	case OpGreaterThan:
		return t.Seek(IntUpperBound(v), nil, false)
	case OpGreaterThanOrEqual:
		return t.Seek(IntLowerBound(v), nil, false)
	default:
		return nil, fmt.Errorf("invalid operation")
	}
}

// LookupInt returns the RecordIDs of every row with value v, in RecordID order.
func (t *BPlusTree) LookupInt(v int64) ([]storageLayer.RecordID, error) {
	return t.collectInt(OpEqual, v)
}

func (t *BPlusTree) collectInt(op Op, v int64) ([]storageLayer.RecordID, error) {
	it, err := t.ScanInt(v, op)
	if err != nil {
		return nil, err
	}
	defer it.Close()

	var rids []storageLayer.RecordID
	for {
		k, ok, err := it.Next()
		if err != nil {
			return nil, err
		}
		if !ok {
			return rids, nil
		}
		_, rid := DecodeIntKey(k)
		rids = append(rids, rid)
	}
}
