package index

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"mydb/src/storageLayer"
)

type Key []byte

var minKey = Key{}

const (
	intSize  = 8
	ridSize  = 2 + 2
	keySize  = intSize + ridSize
	signFlip = uint64(1) << 63
)

var (
	minRid = storageLayer.RecordID{PageId: 0, SlotNumber: 0}
	maxRid = storageLayer.RecordID{PageId: 0xFFFF, SlotNumber: 0xFFFF}
)

func EncodeIntKey(v int64, rid storageLayer.RecordID) Key {
	k := make(Key, keySize)
	binary.BigEndian.PutUint64(k[0:intSize], uint64(v)^signFlip) // flip the most sig bit to sort correctly
	binary.BigEndian.PutUint16(k[intSize:intSize+2], rid.PageId)
	binary.BigEndian.PutUint16(k[intSize+2:intSize+4], rid.SlotNumber)
	return k
}

func DecodeIntKey(k Key) (int64, storageLayer.RecordID) {
	if len(k) != keySize {
		panic(fmt.Sprintf("index: bad key length %d, want %d", len(k), keySize))
	}

	v := int64(binary.BigEndian.Uint64(k[0:intSize]) ^ signFlip)

	rid := storageLayer.RecordID{
		PageId:     binary.BigEndian.Uint16(k[intSize : intSize+2]),
		SlotNumber: binary.BigEndian.Uint16(k[intSize+2 : intSize+4]),
	}

	return v, rid
}

func (k Key) Compare(other Key) int {
	return bytes.Compare(k, other)
}

func IntLowerBound(v int64) Key {
	return EncodeIntKey(v, minRid)
}

func IntUpperBound(v int64) Key {
	return EncodeIntKey(v, maxRid)
}
