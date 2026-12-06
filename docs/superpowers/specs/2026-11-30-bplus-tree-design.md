# B+tree index: design

Date: 2026-11-30
Status: draft, waiting for review

## Intent

mydb is a learning project. The aim is a real disk-backed B+tree, understood all the way through, not just one that works. The tree is built and tested on its own first, then connected to the catalog and executor so that `WHERE col = x` and range predicates stop scanning the whole table.

Mentor mode applies: this document explains what to build and why. Muhammad writes the code, and it gets reviewed afterwards.

## Goals

- A B+tree stored in buffer pool pages, one node per 4 KB page.
- Point lookup, insert (with node and root splits), delete (with borrowing and merging), and an ordered range scan that walks the linked leaves.
- Non-unique indexes, handled by making every key unique: `(value, RecordID)`.
- Unique indexes, handled as a check before insert, using the same key format.
- The tree survives a restart: flush, reopen it from its root page ID, and every key is still there.
- **Stage 1:** int64 keys in fixed-size array nodes.
- **Stage 2:** variable-length keys (any column type) in slotted nodes, with no change to the tree algorithms.

## Non-goals (each comes later, with its own design)

- WAL logging of tree changes, and crash recovery for the tree.
- Freeing pages. Pages emptied by a merge are leaked for now.
- Concurrency (latch crabbing). mydb is single-user.
- Connecting the tree to the catalog and executor (`CREATE INDEX`, using the index in `SELECT`, maintaining it on `INSERT`/`UPDATE`/`DELETE`).
- Bulk loading, prefix or suffix compression, a backward scan.

## Anti-goals: things that would make this a failure even if it works

- **Tree code that knows byte offsets.** If `btree.go` reads `page.Data[...]` directly, stage 2 means rewriting the tree, and the whole point of approach B is lost.
- **Special cases for duplicate keys** inside split, merge or search.
- **A root page ID that changes.** Anything that stores the root (the catalog, later) would then need updating on every root split.

## Constraints from the existing code

- Pages are 4096 bytes and page IDs are `uint16` (`storageLayer/page.go`).
- **Bytes 8–16 of every page hold the LSN.** The buffer pool reads it before writing a dirty page (`bufferPool.go`, `writeDirtyPage`), so node layouts must leave those bytes alone.
- Every `FetchPage` and every `NewPage` must be paired with exactly one `UnPinPage(id, dirty)`. When every frame is pinned, the pool returns `ErrNoUnpinnedFrames`.
- `NewPage` returns a page formatted as a slotted page. The tree must write its own node header straight after allocating one.
- Go, with no external dependencies.

## Approaches considered

| | Approach | Trade-off |
|---|---|---|
| A | int64 keys in array nodes, and nothing more | Quickest way to a working split and merge, but it can never index VARCHAR. Moving past it means rewriting most of the tree. |
| **B** | **Stage 1 int64 array nodes, then stage 2 variable-length slotted nodes, behind a node API** | Learn one hard thing at a time: the algorithms first, then the page format. Ends up as capable as C. **Chosen.** |
| C | Variable-length slotted nodes from day one | Same end point as B, but when a test fails you can't tell a layout bug from an algorithm bug. |

## Design decisions

### 1. Key = (value, RecordID), encoded as bytes that sort correctly

Every index entry is the pair `(column value, RecordID of the row)`. Comparison looks at the value first, then the RecordID's PageId, then its SlotNumber. This makes every key unique, so:

- equality on a non-unique column is a short range scan: seek to `(v, smallest RecordID)` and walk right while the value is still `v`;
- deleting a row's entry is an exact-match delete;
- a split always has a valid separator.

A leaf entry is only the key, because the RecordID is already inside it.

**Unique index:** same key format. Before inserting `(v, rid)`, seek to `(v, smallest RecordID)`. If the first key found has value `v`, reject the insert.

**Encoding (my call): `type Key []byte` from stage 1 on.** Keys are encoded so that `bytes.Compare` gives the right order:

```
stage 1 key (12 bytes):
| value: int64, big-endian, sign bit flipped (8) | PageId big-endian (2) | SlotNumber big-endian (2) |
```

Why flip the sign bit: in two's complement, -1 is `0xFFFF…`, so plain big-endian bytes would sort it after every positive number. Flipping the top bit makes negatives sort first. INT (int32) is widened to int64, so one encoding covers INT and BIGINT.

Why bytes from the start: the tree compares keys with a single `bytes.Compare` and never learns what kind of value is inside. Stage 2 only adds new encoders (VARCHAR, BOOLEAN) and new node internals.

### 2. Node layout, stage 1

Both node kinds share a 16-byte header. Its shape matches the slotted page header where the two overlap:

```
offset  size  field
0       1     nodeType     (1 = leaf, 2 = internal)
1       1     unused
2       2     numKeys
4       2     unused
6       2     nextLeaf     (leaf only; NoNextPageId = 0xFFFF at the end)
8       8     LSN          (owned by the WAL; never touched by node code)
16      …     body
```

**Leaf body:** `numKeys` keys of 12 bytes each, sorted.
Capacity: (4096 − 16) / 12 = **340 keys**.

**Internal body:** `child0 | key1 child1 | key2 child2 | …`
- `child0` holds keys `< key1`.
- `child_i` holds keys `>= key_i` and `< key_(i+1)`.
- Capacity: 2 + 14·n ≤ 4080, so n ≤ **291 keys** (292 children).

Leaves link only forwards (`nextLeaf`). A merge finds its sibling through the parent, so a backward link isn't needed.

### 3. The node API: the boundary between the tree and the page format

The tree code works only through two view types that wrap a `*storageLayer.Page`, for example `LeafNode` and `InternalNode`. They need roughly these operations (Muhammad picks the final names):

- **Both:** `NumKeys`, `KeyAt(i)`, `IsFull`, `IsUnderfull`, `CanLend` (it would stay at least half full after giving one entry away), and a search returning the position where a key is, or would go.
- **Leaf:** `InsertAt(i, key)`, `RemoveAt(i)`, `NextLeaf`/`SetNextLeaf`, `MoveUpperHalfTo(other)`, `AppendAllFrom(other)`.
- **Internal:** `ChildAt(i)`, `ChildIndexFor(key)`, `InsertAt(i, key, rightChild)`, `RemoveAt(i)` (removes `key_i` and `child_i`), the equivalent split and merge helpers, and a `SetKeyAt` to update a separator after a borrow.
- **Init:** `InitLeaf(page)` and `InitInternal(page)`, which write the header onto a freshly allocated page.

`IsFull` and `IsUnderfull` are the only places that decide what "full" means. In stage 1 they count keys; in stage 2 they count bytes. The tree never does that arithmetic itself.

**Minimum occupancy (my call), chosen so a merge always fits:**
- **Leaf:** `leafMin = ceil(leafMax / 2)`. An underfull leaf (`leafMin − 1` keys) merging with a sibling that can't lend (`leafMin` keys) gives `2·leafMin − 1 ≤ leafMax`.
- **Internal:** `internalMin = floor(internalMax / 2)`. An internal merge also pulls the parent's separator down, so it holds `(internalMin − 1) + internalMin + 1 = 2·internalMin ≤ internalMax` keys.

Using the leaf formula for internal nodes is a classic bug: with an odd capacity, the merged node overflows by one key.

**Capacity is configurable (my call).** The tree carries `leafMax` and `internalMax`, which default to the values computed above. Tests set them to something like 4 and 3, so that splits and merges happen after a handful of inserts instead of hundreds.

### 4. The root's page ID never changes

The tree is identified by its root page ID, and that ID is fixed for life.

- **Root split:** allocate two new pages, move the root's entries into them (left half and right half), then turn the root page into an internal node with one separator and two children. Its page ID doesn't change.
- **Root collapse:** when a merge leaves an internal root with 0 keys (and therefore one child), copy that child's contents into the root page. The child's page is leaked (see Non-goals).
- A leaf root may be empty. That's how a new tree starts.

### 5. No parent pointers; record the path during descent

Nodes don't store a pointer to their parent. Splitting an internal node moves half its children to a new page, and every moved child would then need its parent pointer rewritten. That means fetching, dirtying and writing hundreds of pages per split.

Instead, insert and delete descend from the root and remember a path: a stack of `(pageId, childIndex)` entries. When a split or merge needs to change the parent, the parent is the next entry popped off the stack.

**Pinning (my call):** while descending, pin a node, read the child ID, then unpin before moving down. The path holds page IDs, not pinned pages, so a parent is fetched again when it's needed. That's simple and correct for a single user. Once concurrency arrives, descent will hold latches instead ("crabbing"), but that's a later design.

## The algorithms

### Search
From the root: in an internal node, follow `ChildIndexFor(key)`, the last `i` with `key_i <= key` (or `child0` if there isn't one). In the leaf, binary-search for the key.

### Insert
1. Descend to the leaf, recording the path.
2. If the leaf has room, insert at the sorted position. Done.
3. If the leaf is full, **split it:** allocate a new leaf and move the upper half into it. Link `new.next = old.next` and `old.next = new`. Insert the key into whichever half it belongs to.
4. **Copy up** the new leaf's first key into the parent as the separator, with the new leaf as its right child. The key stays in the leaf, because every key must exist in some leaf.
5. If the parent is full, **split the internal node:** the middle key is **pushed up** to its parent and does *not* stay in either half. The child to its right becomes `child0` of the new right node.
6. Repeat up the path. If the root splits, apply decision 4.

The copy-up versus push-up difference is the main thing to get right in insert. Draw it for a small tree before coding it.

### Delete
1. Descend to the leaf, recording the path. If the key isn't there, return `ErrKeyNotFound`.
2. Remove it. If the node is the root, or still at least half full, stop.
3. **Underfull leaf.** Try the left sibling first, then the right. Siblings are found through the parent, and only siblings with the *same* parent count.
   - **Borrow** if the sibling `CanLend`. Move one key across: the left sibling gives its last key, or the right sibling gives its first. Update the parent's separator to the right node's new first key.
   - **Merge** otherwise. Append the right node into the left, set `left.next = right.next`, and remove the separator and the right child pointer from the parent.
4. **Underfull internal node.**
   - **Borrow** works as a rotation through the parent: the parent's separator moves down into this node, the sibling's edge key moves up to replace it, and the sibling's edge child pointer moves across with it.
   - **Merge** pulls the parent's separator *down* between the two nodes' entries, because an internal merge needs it as the middle key. Then remove it from the parent.
5. Repeat up the path. If the root ends up internal with 0 keys, apply root collapse (decision 4).

Leaf and internal borrows and merges are four different operations. Each gets its own test.

### Range scan
`Seek(lower Key)` descends to the leaf where `lower` belongs and returns an iterator at the first key `>= lower`. `Next()` returns keys in order and follows `nextLeaf` across leaf boundaries. As in `tableManager/scanner.go`, the iterator keeps only the current leaf pinned, and `Close()` unpins it. The caller stops when a key passes its upper bound. The tree doesn't need to know about upper bounds.

## Public API (stage 1)

Package: `src/index`.

```go
NewBPlusTree(bm *storageLayer.BufferManager) (*BPlusTree, error)              // allocates an empty leaf root
OpenBPlusTree(bm *storageLayer.BufferManager, rootPageId uint16) *BPlusTree
(t) RootPageId() uint16
(t) Insert(key Key) error
(t) Delete(key Key) error                                                    // ErrKeyNotFound
(t) Seek(lower Key) (*Iterator, error)
(it) Next() (Key, bool, error)                                               // false at the end
(it) Close()

EncodeIntKey(v int64, rid storageLayer.RecordID) Key
DecodeIntKey(k Key) (int64, storageLayer.RecordID)
```

`Contains(key)` is just `Seek` followed by an equality check, so it doesn't need its own tree code.

Suggested files: `key.go`, `leaf_node.go`, `internal_node.go`, `btree.go`, `iterator.go`, plus a `_test.go` file for each.

## Testing strategy

- **Small capacities** (`leafMax = 4`, `internalMax = 3`) so that splits, multi-level trees and merges happen after a few dozen keys.
- **A small buffer pool** (for example 8 frames). A forgotten `UnPinPage` then fails fast with `ErrNoUnpinnedFrames` instead of hiding.
- **An invariant checker** (test-only `checkInvariants()`), run after every operation in tests:
  1. all leaves are at the same depth;
  2. keys inside every node are strictly increasing;
  3. every key in `child_i` is within `[key_i, key_(i+1))` of its parent;
  4. every node except the root has at least the minimum number of keys;
  5. walking the leaf chain from the leftmost leaf returns every key exactly once, in order.
- **Randomized model test:** thousands of random inserts and deletes from a fixed seed, mirrored in a sorted Go slice. After each step run the invariants and compare a full scan with the slice. When a run fails, the seed reproduces it.
- **Persistence test:** insert, `FlushAll`, open a new buffer pool on the same file, `OpenBPlusTree` with the same root ID, and scan.
- **Named edge cases:** a split at the first and last position, a root split, a root collapse, a borrow from each side, a merge with each side, deleting the last key of a leaf (the separator in the parent may now be a key that no longer exists, which is allowed, and the test should show it).

## Build order

Each step ends with passing tests before the next one starts.

1. `Key` encoding and comparison, including negatives and the RecordID tie-break.
2. Leaf node view: init, insert, remove, search, full/underfull.
3. Single-leaf tree: Insert, Delete and Seek, with no splitting yet (capacity errors are fine).
4. Leaf split, internal node view, and root split using the fixed-root move. The tree is now two levels deep.
5. Internal split, for trees of any depth. Add the invariant checker and a randomized insert-only test.
6. Iterator across leaves, and range scans.
7. Delete: leaf borrow, leaf merge, internal borrow, internal merge, root collapse. Randomized mixed insert/delete test.
8. Persistence test.
9. **Stage 2:** order-preserving encoders for VARCHAR and BOOLEAN, and slotted node internals where full and underfull are measured in bytes. Every test from steps 1–8 must still pass with the tree code unchanged.

## Left to the builder

- Method names and the exact split point for odd counts (with an odd count, either side may take the extra key).
- Binary or linear search inside a node. Binary is the usual choice, but linear is fine to start with.
- Error values and messages.
- The VARCHAR encoding in stage 2. It must stay correctly ordered when the RecordID is appended, so `"ab"` must sort before `"abc"` whatever bytes follow. Work that out when stage 2 starts.

## Known consequences, accepted for now

- Pages emptied by merges and root collapses are never reused, so the file only grows.
- Tree changes aren't in the WAL. A crash in the middle of a split can leave a broken tree. The WAL design for the tree will most likely log whole-page images for structural changes.
