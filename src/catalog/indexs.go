package catalog

import (
	"errors"
	"fmt"
	"mydb/src/index"
	"mydb/src/tuple"
	"strings"
)

var (
	ErrIndexExists     = errors.New("catalog: index already exists")
	ErrReservedName    = errors.New("catalog: names starting with __ are reserved")
	ErrIndexColumnType = errors.New("catalog: column type cannot be indexed")
)

const (
	reservedPrefix   = "__"
	indexesTableName = "__indexes"
)

// IndexInfo, this is what the executor use
type IndexInfo struct {
	Name       string
	TableName  string
	ColumnName string
	ColumnIdx  int // position of the column in the table's schema
	KeyType    tuple.TypeID
	Tree       *index.BPlusTree
}

// indexEntry is one decoded row of __indexes table.
type indexEntry struct {
	name, table, column  string
	keyType              tuple.TypeID
	rootPageId           uint16
	leafMax, internalMax int
}

// indexes table fixed schema
func indexesSchema() *tuple.Schema {
	schema, err := tuple.NewSchema([]tuple.Column{
		{Name: "index_name", Type: tuple.TypeVarchar},
		{Name: "table_name", Type: tuple.TypeVarchar},
		{Name: "column_name", Type: tuple.TypeVarchar},
		{Name: "key_type", Type: tuple.TypeBigInt},
		{Name: "root_page_id", Type: tuple.TypeBigInt},
		{Name: "leaf_max_keys", Type: tuple.TypeBigInt},
		{Name: "internal_max_keys", Type: tuple.TypeBigInt},
	})

	if err != nil {
		panic(fmt.Sprintf("catalog: invalid __indexes schema: %v", err))
	}
	return schema
}

// opens the __indixes table or create if not exist & assign catalog index related stuff
func (c *Catalog) openIndexesTable() error {
	schema := indexesSchema()
	ser, err := tuple.NewSerializer(schema)
	if err != nil {
		return err
	}

	heap, _, err := c.GetTable(indexesTableName)
	if errors.Is(err, ErrTableNotFound) {
		heap, err = c.createTable(indexesTableName, schema) // lowercase: CreateTable rejects __ names
	}
	if err != nil {
		return err
	}

	c.indexes = heap
	c.indexSerializer = ser
	return nil
}

// creating an empty index on selected column
func (c *Catalog) CreateIndex(indexName, tableName, columnName string) (*IndexInfo, error) {
	if indexName == "" {
		return nil, errors.New("catalog: index name is empty")
	}

	// 1. validate duplication on name and column
	var dupErr error
	err := c.scanIndexes(func(e indexEntry) bool {
		switch {
		case e.name == indexName:
			dupErr = fmt.Errorf("%w: %q", ErrIndexExists, indexName)
		case e.table == tableName && e.column == columnName:
			dupErr = fmt.Errorf("%w: %q already indexes %s.%s", ErrIndexExists, e.name, tableName, columnName)
		default:
			return true
		}
		return false
	})
	if err != nil {
		return nil, err
	}
	if dupErr != nil {
		return nil, dupErr
	}

	// 2. validate that the table and column exist, and the column type can be indexed
	_, schema, err := c.lookup(tableName)
	if err != nil {
		return nil, err
	}
	colIdx, err := schema.GetColumnIndex(columnName)
	if err != nil {
		return nil, fmt.Errorf("%w: %q", err, columnName)
	}
	col, _ := schema.GetColumn(colIdx)
	if col.Type != tuple.TypeInt && col.Type != tuple.TypeBigInt {
		return nil, fmt.Errorf("%w: %s.%s is %s", ErrIndexColumnType, tableName, columnName, col.Type)
	}

	// 3. create the b+tree
	tree, err := index.NewBPlusTree(c.bm, index.DefaultLeafMaxKeys, index.DefaultInternalMaxKeys)
	if err != nil {
		return nil, err
	}

	e := indexEntry{
		name:        indexName,
		table:       tableName,
		column:      columnName,
		keyType:     col.Type,
		rootPageId:  tree.RootPageId(),
		leafMax:     index.DefaultLeafMaxKeys,
		internalMax: index.DefaultInternalMaxKeys,
	}
	// insert row for this index on indexes table
	if err := c.insertIndexEntry(e); err != nil {
		return nil, err
	}

	return &IndexInfo{
		Name:       indexName,
		TableName:  tableName,
		ColumnName: columnName,
		ColumnIdx:  colIdx,
		KeyType:    col.Type,
		Tree:       tree,
	}, nil
}

// GetIndexes returns every index on tableName, each with its tree opened.
func (c *Catalog) GetIndexes(tableName string) ([]*IndexInfo, error) {
	_, schema, err := c.lookup(tableName)
	if err != nil {
		return nil, err
	}

	var out []*IndexInfo
	var resolveErr error
	err = c.scanIndexes(func(e indexEntry) bool {
		if e.table != tableName {
			return true
		}
		colIdx, err := schema.GetColumnIndex(e.column)
		if err != nil {
			resolveErr = fmt.Errorf("catalog: index %q points at missing column %q: %w", e.name, e.column, err)
			return false
		}
		out = append(out, &IndexInfo{
			Name:       e.name,
			TableName:  e.table,
			ColumnName: e.column,
			ColumnIdx:  colIdx,
			KeyType:    e.keyType,
			Tree:       index.OpenBPlusTree(c.bm, e.rootPageId, e.leafMax, e.internalMax),
		})
		return true
	})
	if err != nil {
		return nil, err
	}
	if resolveErr != nil {
		return nil, resolveErr
	}
	return out, nil
}

func (c *Catalog) scanIndexes(fn func(e indexEntry) bool) error {
	scanner := c.indexes.NewScanner()
	defer scanner.Close()

	for {
		_, data, ok, err := scanner.Next()
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
		e, err := c.decodeIndexEntry(data)
		if err != nil {
			return err
		}
		if !fn(e) {
			return nil
		}
	}
}

func (c *Catalog) decodeIndexEntry(data []byte) (indexEntry, error) {
	row, err := c.indexSerializer.Deserialize(data)
	if err != nil {
		return indexEntry{}, err
	}
	name, _ := row.Value(0).AsVarchar()
	table, _ := row.Value(1).AsVarchar()
	column, _ := row.Value(2).AsVarchar()
	keyType, _ := row.Value(3).AsBigInt()
	root, _ := row.Value(4).AsBigInt()
	leafMax, _ := row.Value(5).AsBigInt()
	internalMax, _ := row.Value(6).AsBigInt()

	return indexEntry{
		name:        name,
		table:       table,
		column:      column,
		keyType:     tuple.TypeID(keyType),
		rootPageId:  uint16(root),
		leafMax:     int(leafMax),
		internalMax: int(internalMax),
	}, nil
}

func (c *Catalog) insertIndexEntry(e indexEntry) error {
	row := tuple.NewTuple([]tuple.Value{
		tuple.NewVarcharValue(e.name),
		tuple.NewVarcharValue(e.table),
		tuple.NewVarcharValue(e.column),
		tuple.NewBigIntValue(int64(e.keyType)),
		tuple.NewBigIntValue(int64(e.rootPageId)),
		tuple.NewBigIntValue(int64(e.leafMax)),
		tuple.NewBigIntValue(int64(e.internalMax)),
	})
	data, err := c.indexSerializer.Serialize(row)
	if err != nil {
		return err
	}
	_, err = c.indexes.Insert(data)
	return err
}

// this function prevents users from creating tables with __ prefix as this prefix
// used with system tables like indexes table
func IsSystemTable(name string) bool {
	return strings.HasPrefix(name, reservedPrefix)
}
