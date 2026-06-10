package migration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	milvusclient "github.com/milvus-io/milvus-sdk-go/v2/client"
)

// defaultMilvusMigrationBatchSize is the default per-batch record count used
// when paging Milvus query results through the SDK QueryIterator. The iterator
// pages with a primary-key cursor, so this value only tunes round trips and
// never limits how many total records a migration read can return.
//
// defaultMilvusMigrationBatchSize 是通过 SDK QueryIterator 分页读取 Milvus 查询结果时
// 的默认单批记录数。该迭代器使用主键游标分页，因此这个值只影响往返次数，
// 不会限制一次迁移读取能返回的总记录数。
const defaultMilvusMigrationBatchSize = 1000

// maxMilvusMigrationQueryBatchSize caps a single iterator batch at the Milvus
// server-side query window limit (offset+limit must stay within 16384), keeping
// each underlying query request acceptable regardless of caller configuration.
//
// maxMilvusMigrationQueryBatchSize 将单个迭代批次限制在 Milvus 服务端查询窗口上限内
// （offset+limit 不得超过 16384），从而无论调用方如何配置，每次底层查询请求都可被服务端接受。
const maxMilvusMigrationQueryBatchSize = 16384

// clampMilvusMigrationQueryBatchSize normalizes a caller-provided batch size to
// the safe range [1, maxMilvusMigrationQueryBatchSize], defaulting non-positive
// values to defaultMilvusMigrationBatchSize.
//
// clampMilvusMigrationQueryBatchSize 将调用方提供的批大小规范到安全区间
// [1, maxMilvusMigrationQueryBatchSize]，非正值回退为 defaultMilvusMigrationBatchSize。
func clampMilvusMigrationQueryBatchSize(batchSize int) int {
	if batchSize <= 0 {
		return defaultMilvusMigrationBatchSize
	}
	if batchSize > maxMilvusMigrationQueryBatchSize {
		return maxMilvusMigrationQueryBatchSize
	}
	return batchSize
}

// milvusMigrationQueryRequest defines the parameters for querying records from Milvus.
//
// milvusMigrationQueryRequest 定义了从 Milvus 查询记录的参数。
type milvusMigrationQueryRequest struct {
	Collection     string
	IDField        string
	VectorField    string
	ScalarFields   []string
	DynamicField   string
	PartitionField string
	BatchSize      int
	AllFields      bool
}

// milvusMigrationQueryBatch represents a batch of normalized records returned by a query.
//
// milvusMigrationQueryBatch 代表了查询返回的一批规范化记录。
type milvusMigrationQueryBatch struct {
	Records []VectorMigrationRecord
}

// milvusMigrationQueryIterator abstracts the iteration over batches of query results.
//
// milvusMigrationQueryIterator 抽象了对查询结果批次的迭代操作。
type milvusMigrationQueryIterator interface {
	Next(ctx context.Context) (milvusMigrationQueryBatch, error)
	Close()
}

// milvusMigrationSDKClient abstracts the underlying Milvus SDK operations needed for migration.
//
// milvusMigrationSDKClient 抽象了迁移所需的底层 Milvus SDK 操作。
type milvusMigrationSDKClient interface {
	Count(ctx context.Context, collection string) (int, error)
	Query(ctx context.Context, req milvusMigrationQueryRequest) (milvusMigrationQueryIterator, error)
	Close(ctx context.Context) error
}

type milvusMigrationSDKClientFactory func(ctx context.Context, address string) (milvusMigrationSDKClient, error)

// milvusSDKMigrationReader is a real Milvus SDK implementation of the migration reader.
//
// milvusSDKMigrationReader 是迁移读取器的真实 Milvus SDK 实现。
type milvusSDKMigrationReader struct {
	address   string
	batchSize int
	factory   milvusMigrationSDKClientFactory
}

// newMilvusSDKMigrationReader creates a new reader configured with the real Milvus client.
//
// newMilvusSDKMigrationReader 创建一个使用真实 Milvus 客户端配置的新读取器。
func newMilvusSDKMigrationReader(address string) *milvusSDKMigrationReader {
	return newMilvusSDKMigrationReaderWithClientFactory(address, defaultMilvusMigrationBatchSize, newRealMilvusMigrationSDKClient)
}

func newMilvusSDKMigrationReaderWithClientFactory(address string, batchSize int, factory milvusMigrationSDKClientFactory) *milvusSDKMigrationReader {
	return &milvusSDKMigrationReader{address: address, batchSize: clampMilvusMigrationQueryBatchSize(batchSize), factory: factory}
}

// ReadMilvusMigrationRecords fetches all records from the specified Milvus collection,
// automatically mapping them to the neutral VectorMigrationRecord format.
//
// ReadMilvusMigrationRecords 从指定的 Milvus 集合中拉取所有记录，
// 并自动将它们映射为中立的 VectorMigrationRecord 格式。
func (r *milvusSDKMigrationReader) ReadMilvusMigrationRecords(ctx context.Context, collection, idField, vectorField string) ([]VectorMigrationRecord, error) {
	return r.ReadMilvusMigrationRecordsWithMapping(ctx, MilvusMigrationReadRequest{Collection: collection, IDField: idField, VectorField: vectorField})
}

// ReadMilvusMigrationRecordsWithMapping fetches mapped full records from Milvus
// by paging the collection until the source iterator is exhausted.
//
// The collection row_count statistic is intentionally never used as a query
// limit: Milvus statistics lag behind reality (they include deleted-but-not-yet
// compacted rows and exclude unflushed segments). Instead the reader streams
// batches until EOF and then cross-checks the actual read count against the
// statistic. Reading more records than row_count is accepted because statistic
// understatement is known Milvus behavior and the actual read wins. Reading
// fewer records than row_count returns an error, because the gap may hide a
// truncated read; operators should flush/compact the collection and retry
// (collections with many un-compacted deletes can also trip this check until
// compaction runs). Rejecting is deliberate: it prefers a retryable failure
// over silently migrating an incomplete record set.
//
// ReadMilvusMigrationRecordsWithMapping 从 Milvus 按 mapping 配置分页拉取完整记录，
// 直至源迭代器耗尽。
// 集合的 row_count 统计被刻意排除在查询 limit 之外：Milvus 统计值滞后于真实数据
// （包含已删除但未 compaction 的行、不包含未 flush 的 segment）。读取器改为持续分批
// 读取直到 EOF，再将实际读取数与统计值交叉比对。实际读取数多于 row_count 属于已知的
// 统计偏低行为，以实际读取为准；实际读取数少于 row_count 则返回错误，因为该差距可能
// 掩盖被截断的读取——操作者应先 flush/compact 集合后重试（存在大量未 compaction 删除
// 的集合在 compaction 前也可能触发该校验）。拒绝是有意为之：宁可返回可重试的失败，
// 也不静默迁移不完整的记录集。
func (r *milvusSDKMigrationReader) ReadMilvusMigrationRecordsWithMapping(ctx context.Context, request MilvusMigrationReadRequest) ([]VectorMigrationRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r.address == "" {
		return nil, errors.New("milvus address is required")
	}
	if r.factory == nil {
		r.factory = newRealMilvusMigrationSDKClient
	}
	client, err := r.factory(ctx, r.address)
	if err != nil {
		return nil, fmt.Errorf("connect milvus migration reader: %w", err)
	}
	defer func() { _ = client.Close(context.Background()) }()
	count, err := client.Count(ctx, request.Collection)
	if err != nil {
		return nil, fmt.Errorf("count milvus migration records: %w", err)
	}
	iterator, err := client.Query(ctx, milvusMigrationQueryRequest{
		Collection:     request.Collection,
		IDField:        request.IDField,
		VectorField:    request.VectorField,
		ScalarFields:   append([]string(nil), request.ScalarFields...),
		DynamicField:   request.DynamicField,
		PartitionField: request.PartitionField,
		BatchSize:      clampMilvusMigrationQueryBatchSize(r.batchSize),
		AllFields:      true,
	})
	if err != nil {
		return nil, fmt.Errorf("create milvus migration query: %w", err)
	}
	defer iterator.Close()
	// Pre-allocation is capped because count comes from unvalidated server-side
	// statistics; a corrupted row_count must not drive an unbounded allocation
	// before any data is read.
	const maxPreallocatedMigrationRecords = 1 << 20
	records := make([]VectorMigrationRecord, 0, min(count, maxPreallocatedMigrationRecords))
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		batch, err := iterator.Next(ctx)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read milvus query batch: %w", err)
		}
		if len(batch.Records) == 0 {
			break
		}
		records = append(records, copyVectorMigrationRecords(batch.Records)...)
	}
	// Cross-checking the cursor read against row_count statistics assumes the
	// source collection is quiescent during migration: concurrent inserts during
	// the read can mask a real truncation (TOCTOU window between Count and the
	// iterator pass). Collections with duplicate primary keys also trip this
	// check permanently, because the query path reduces duplicates by primary
	// key while row_count statistics count every inserted row.
	if len(records) < count {
		return nil, fmt.Errorf("milvus migration read %d records from collection %q but statistics reported row_count %d: source statistics and readable data are inconsistent, flush/compact the collection (or deduplicate primary keys) and retry", len(records), request.Collection, count)
	}
	return records, nil
}

// realMilvusMigrationSDKClient implements milvusMigrationSDKClient using the official Go SDK.
//
// realMilvusMigrationSDKClient 使用官方 Go SDK 实现了 milvusMigrationSDKClient 接口。
type realMilvusMigrationSDKClient struct {
	client milvusclient.Client
}

func newRealMilvusMigrationSDKClient(ctx context.Context, address string) (milvusMigrationSDKClient, error) {
	client, err := milvusclient.NewClient(ctx, milvusclient.Config{Address: address})
	if err != nil {
		return nil, err
	}
	return realMilvusMigrationSDKClient{client: client}, nil
}

func (c realMilvusMigrationSDKClient) Count(ctx context.Context, collection string) (int, error) {
	stats, err := c.client.GetCollectionStatistics(ctx, collection)
	if err != nil {
		return 0, err
	}
	rowCount, ok := stats["row_count"]
	if !ok {
		return 0, errors.New("milvus stats missing row_count")
	}
	count, err := strconv.Atoi(rowCount)
	if err != nil {
		return 0, fmt.Errorf("parse milvus row_count %q: %w", rowCount, err)
	}
	return count, nil
}

func (c realMilvusMigrationSDKClient) Query(ctx context.Context, req milvusMigrationQueryRequest) (milvusMigrationQueryIterator, error) {
	outputFields := []string{req.IDField, req.VectorField}
	outputFields = append(outputFields, req.ScalarFields...)
	if req.DynamicField != "" {
		outputFields = append(outputFields, req.DynamicField)
	}
	if req.PartitionField != "" && req.PartitionField != req.DynamicField {
		if req.PartitionField == milvusSeedPartitionMetadataField && req.DynamicField == milvusSeedDynamicMetadataField {
			// Partition metadata is stored inside the dynamic JSON column for seeded complex fixtures.
		} else {
			outputFields = append(outputFields, req.PartitionField)
		}
	}
	option := milvusclient.NewQueryIteratorOption(req.Collection).
		WithOutputFields(outputFields...).
		WithBatchSize(clampMilvusMigrationQueryBatchSize(req.BatchSize))
	sdkIterator, err := c.client.QueryIterator(ctx, option)
	if err != nil {
		return nil, err
	}
	return &realMilvusMigrationQueryIterator{iterator: sdkIterator, request: req}, nil
}

func (c realMilvusMigrationSDKClient) Close(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return c.client.Close()
}

// milvusSDKResultSetIterator abstracts the cursor-paged SDK QueryIterator so the
// batch conversion logic stays unit-testable without a live Milvus server.
//
// milvusSDKResultSetIterator 抽象了基于游标分页的 SDK QueryIterator，
// 使批次转换逻辑无需真实 Milvus 服务即可被单元测试。
type milvusSDKResultSetIterator interface {
	Next(ctx context.Context) (milvusclient.ResultSet, error)
}

// realMilvusMigrationQueryIterator adapts the SDK QueryIterator into the
// migration batch iterator contract. The SDK iterator pages with a primary-key
// cursor expression, so traversal is not bounded by the Milvus query window
// limit and reads the full collection batch by batch until io.EOF.
//
// realMilvusMigrationQueryIterator 将 SDK QueryIterator 适配为迁移批次迭代器契约。
// SDK 迭代器使用主键游标表达式分页，因此遍历不受 Milvus 查询窗口上限约束，
// 会逐批读取整个集合直到返回 io.EOF。
type realMilvusMigrationQueryIterator struct {
	iterator milvusSDKResultSetIterator
	request  milvusMigrationQueryRequest
}

func (i *realMilvusMigrationQueryIterator) Next(ctx context.Context) (milvusMigrationQueryBatch, error) {
	if err := ctx.Err(); err != nil {
		return milvusMigrationQueryBatch{}, err
	}
	resultSet, err := i.iterator.Next(ctx)
	if errors.Is(err, io.EOF) {
		return milvusMigrationQueryBatch{}, io.EOF
	}
	if err != nil {
		return milvusMigrationQueryBatch{}, err
	}
	if resultSet.Len() == 0 {
		return milvusMigrationQueryBatch{}, io.EOF
	}
	return convertMilvusMigrationResultSet(resultSet, i.request)
}

func (i *realMilvusMigrationQueryIterator) Close() {}

// convertMilvusMigrationResultSet maps one SDK result-set batch into normalized
// migration records using the field layout described by the query request.
//
// convertMilvusMigrationResultSet 按查询请求描述的字段布局，
// 将一个 SDK 结果集批次映射为规范化的迁移记录。
func convertMilvusMigrationResultSet(resultSet milvusclient.ResultSet, request milvusMigrationQueryRequest) (milvusMigrationQueryBatch, error) {
	idColumn := resultSet.GetColumn(request.IDField)
	if idColumn == nil {
		return milvusMigrationQueryBatch{}, fmt.Errorf("milvus query result missing id field %q", request.IDField)
	}
	vectorColumn := resultSet.GetColumn(request.VectorField)
	if vectorColumn == nil {
		return milvusMigrationQueryBatch{}, fmt.Errorf("milvus query result missing vector field %q", request.VectorField)
	}
	scalarColumns, err := milvusMigrationScalarColumns(resultSet, request)
	if err != nil {
		return milvusMigrationQueryBatch{}, err
	}
	requestColumns := milvusRecordRequestColumns{
		idColumn:        idColumn,
		vectorColumn:    vectorColumn,
		scalarColumns:   scalarColumns,
		dynamicColumn:   milvusMigrationOptionalColumn(resultSet, request.DynamicField),
		partitionColumn: milvusMigrationPartitionColumn(resultSet, request),
		idField:         request.IDField,
		vectorField:     request.VectorField,
		dynamicField:    request.DynamicField,
		partitionField:  request.PartitionField,
	}
	records := make([]VectorMigrationRecord, resultSet.Len())
	for index := 0; index < resultSet.Len(); index++ {
		record, err := readMilvusMigrationRecord(requestColumns, index)
		if err != nil {
			return milvusMigrationQueryBatch{}, err
		}
		records[index] = record
	}
	return milvusMigrationQueryBatch{Records: records}, nil
}

func milvusMigrationScalarColumns(resultSet milvusclient.ResultSet, request milvusMigrationQueryRequest) (map[string]milvusResultColumn, error) {
	scalarColumns := map[string]milvusResultColumn{}
	for _, field := range request.ScalarFields {
		column := resultSet.GetColumn(field)
		if column == nil {
			return nil, fmt.Errorf("milvus query result missing scalar field %q", field)
		}
		scalarColumns[field] = column
	}
	return scalarColumns, nil
}

func milvusMigrationPartitionColumn(resultSet milvusclient.ResultSet, request milvusMigrationQueryRequest) milvusResultColumn {
	if request.PartitionField == "" {
		return nil
	}
	if request.PartitionField == milvusSeedPartitionMetadataField && request.DynamicField == milvusSeedDynamicMetadataField {
		return milvusMigrationOptionalColumn(resultSet, request.DynamicField)
	}
	return milvusMigrationOptionalColumn(resultSet, request.PartitionField)
}

func milvusMigrationOptionalColumn(resultSet milvusclient.ResultSet, field string) milvusResultColumn {
	if field == "" {
		return nil
	}
	return resultSet.GetColumn(field)
}

type milvusRecordRequestColumns struct {
	idColumn        milvusResultColumn
	vectorColumn    milvusResultColumn
	scalarColumns   map[string]milvusResultColumn
	dynamicColumn   milvusResultColumn
	partitionColumn milvusResultColumn
	idField         string
	vectorField     string
	dynamicField    string
	partitionField  string
}

func readMilvusMigrationRecord(columns milvusRecordRequestColumns, index int) (VectorMigrationRecord, error) {
	id, err := milvusColumnValueAsString(columns.idColumn, index)
	if err != nil {
		return VectorMigrationRecord{}, fmt.Errorf("read milvus id at index %d: %w", index, err)
	}
	value, err := columns.vectorColumn.Get(index)
	if err != nil {
		return VectorMigrationRecord{}, fmt.Errorf("read milvus vector at index %d: %w", index, err)
	}
	vector32, ok := value.([]float32)
	if !ok {
		return VectorMigrationRecord{}, fmt.Errorf("milvus vector field %q at index %d has type %T", columns.vectorField, index, value)
	}
	record := VectorMigrationRecord{ID: id, Vector: float32VectorToFloat64(vector32)}
	if len(columns.scalarColumns) > 0 {
		scalars, err := readMilvusScalars(columns.scalarColumns, index)
		if err != nil {
			return VectorMigrationRecord{}, err
		}
		record.Scalars = scalars
	}
	if columns.dynamicColumn != nil {
		metadata, err := readMilvusDynamicMetadata(columns.dynamicColumn, columns.partitionField, index)
		if err != nil {
			return VectorMigrationRecord{}, err
		}
		record.DynamicMetadata = metadata
	}
	if columns.partitionColumn != nil {
		partition, err := readMilvusPartitionMetadata(columns.partitionColumn, columns.partitionField, index)
		if err != nil {
			return VectorMigrationRecord{}, err
		}
		record.Partition = partition
	}
	return record, nil
}

func readMilvusScalars(columns map[string]milvusResultColumn, index int) (map[string]any, error) {
	scalars := make(map[string]any, len(columns))
	for field, column := range columns {
		value, err := column.Get(index)
		if err != nil {
			return nil, fmt.Errorf("read milvus scalar field %q at index %d: %w", field, index, err)
		}
		scalars[field] = value
	}
	return scalars, nil
}

type milvusResultColumn interface {
	Get(int) (any, error)
	GetAsString(int) (string, error)
	GetAsInt64(int) (int64, error)
}

// milvusColumnValueAsString reads one column value as its string form. The
// official SDK only implements GetAsString on string-typed columns and returns
// a fixed conversion error for Int64 primary keys, so this helper falls back to
// GetAsInt64 and formats the value to keep Int64 primary-key collections
// migratable.
//
// milvusColumnValueAsString 以字符串形式读取一个列值。官方 SDK 仅在字符串类型列上
// 实现 GetAsString，对 Int64 主键列恒返回固定的转换错误，因此该辅助函数会回退到
// GetAsInt64 并格式化数值，使 Int64 主键集合仍可被迁移读取。
func milvusColumnValueAsString(column milvusResultColumn, index int) (string, error) {
	value, err := column.GetAsString(index)
	if err == nil {
		return value, nil
	}
	if int64Value, int64Err := column.GetAsInt64(index); int64Err == nil {
		return strconv.FormatInt(int64Value, 10), nil
	}
	return "", err
}

func readMilvusPartitionMetadata(column milvusResultColumn, field string, index int) (string, error) {
	if field == milvusSeedPartitionMetadataField {
		metadata, err := readMilvusDynamicMetadata(column, "", index)
		if err != nil {
			if partition, stringErr := milvusColumnValueAsString(column, index); stringErr == nil {
				return partition, nil
			}
			return "", err
		}
		if metadata == nil {
			return "", nil
		}
		value, ok := metadata[milvusSeedPartitionMetadataField]
		if !ok || value == nil {
			return "", nil
		}
		partition, ok := value.(string)
		if !ok {
			return "", fmt.Errorf("milvus partition metadata field %q at index %d has type %T", field, index, value)
		}
		return partition, nil
	}
	partition, err := milvusColumnValueAsString(column, index)
	if err != nil {
		return "", fmt.Errorf("read milvus partition field %q at index %d: %w", field, index, err)
	}
	return partition, nil
}

func readMilvusDynamicMetadata(column milvusResultColumn, partitionField string, index int) (map[string]any, error) {
	value, err := column.Get(index)
	if err != nil {
		return nil, fmt.Errorf("read milvus dynamic metadata at index %d: %w", index, err)
	}
	if value == nil {
		return nil, nil
	}
	switch typed := value.(type) {
	case map[string]any:
		return filterMilvusDynamicMetadata(copyMigrationValueMap(typed), partitionField), nil
	case []byte:
		return decodeMilvusDynamicMetadataJSON(typed, partitionField, index)
	case string:
		return decodeMilvusDynamicMetadataJSON([]byte(typed), partitionField, index)
	default:
		return map[string]any{"value": typed}, nil
	}
}

func decodeMilvusDynamicMetadataJSON(data []byte, partitionField string, index int) (map[string]any, error) {
	if len(data) == 0 {
		return nil, nil
	}
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		return nil, fmt.Errorf("decode milvus dynamic metadata at index %d: %w", index, err)
	}
	return filterMilvusDynamicMetadata(decoded, partitionField), nil
}

func filterMilvusDynamicMetadata(metadata map[string]any, partitionField string) map[string]any {
	if partitionField == milvusSeedPartitionMetadataField {
		delete(metadata, milvusSeedPartitionMetadataField)
	}
	return metadata
}

// pgvectorMigrationDB abstracts the execution of PostgreSQL queries.
//
// pgvectorMigrationDB 抽象了 PostgreSQL 查询的执行逻辑。
type pgvectorMigrationDB interface {
	Exec(ctx context.Context, sql string, args ...any) error
}

type pgvectorMigrationCopyDB interface {
	Begin(ctx context.Context) (pgvectorMigrationCopyTx, error)
}

type pgvectorMigrationCopyTx interface {
	Exec(ctx context.Context, sql string, args ...any) error
	CopyFrom(ctx context.Context, tableName pgx.Identifier, columnNames []string, rowSrc pgx.CopyFromSource) (int64, error)
	Commit(ctx context.Context) error
	Rollback(ctx context.Context) error
}

// pgxPGVectorMigrationWriter is a real pgx-backed pgvector migration target writer.
//
// pgxPGVectorMigrationWriter 是一个使用 pgx 驱动的真实 pgvector 迁移目标端写入器。
type pgxPGVectorMigrationWriter struct {
	connectionURL string
	db            pgvectorMigrationDB
	copyDB        pgvectorMigrationCopyDB
}

func newPGXPGVectorMigrationWriter(connectionURL string) *pgxPGVectorMigrationWriter {
	return &pgxPGVectorMigrationWriter{connectionURL: connectionURL}
}

func newPGXPGVectorMigrationWriterWithDB(db pgvectorMigrationDB) *pgxPGVectorMigrationWriter {
	return &pgxPGVectorMigrationWriter{db: db}
}

func newPGXPGVectorMigrationWriterWithCopyDB(db pgvectorMigrationCopyDB) *pgxPGVectorMigrationWriter {
	return &pgxPGVectorMigrationWriter{copyDB: db}
}

// WritePGVectorMigrationRecords performs an upsert of the normalized records into the target pgvector table.
//
// WritePGVectorMigrationRecords 将规范化的记录以 upsert（插入或更新）语义写入目标 pgvector 表中。
func (w *pgxPGVectorMigrationWriter) WritePGVectorMigrationRecords(ctx context.Context, table, idColumn, vectorColumn string, records []VectorMigrationRecord) error {
	return w.WritePGVectorMigrationRecordsWithMapping(ctx, PGVectorMigrationWriteRequest{Table: table, IDColumn: idColumn, VectorColumn: vectorColumn, Records: records})
}

// WritePGVectorMigrationRecordsWithMapping performs a mapped full-record upsert into the target pgvector table.
//
// WritePGVectorMigrationRecordsWithMapping 按 mapping 将完整记录以 upsert 语义写入目标 pgvector 表。
func (w *pgxPGVectorMigrationWriter) WritePGVectorMigrationRecordsWithMapping(ctx context.Context, request PGVectorMigrationWriteRequest) error {
	db, err := w.database(ctx)
	if err != nil {
		return err
	}
	sql := pgvectorMigrationMappedUpsertSQL(request)
	for _, record := range request.Records {
		args, err := pgvectorMigrationMappedArgs(record, request)
		if err != nil {
			return err
		}
		if err := db.Exec(ctx, sql, args...); err != nil {
			return fmt.Errorf("upsert pgvector migration record %q: %w", record.ID, err)
		}
	}
	return nil
}

// WritePGVectorMigrationRecordsWithMappingCopy performs a mapped full-record COPY through a staging table.
//
// It exposes the internal COPY seam on the real writer so future migration target
// routing can select it explicitly while current production routing remains on
// WritePGVectorMigrationRecordsWithMapping.
func (w *pgxPGVectorMigrationWriter) WritePGVectorMigrationRecordsWithMappingCopy(ctx context.Context, request PGVectorMigrationWriteRequest) error {
	return w.copyPGVectorMigrationRecords(ctx, request)
}

func (w *pgxPGVectorMigrationWriter) copyPGVectorMigrationRecords(ctx context.Context, request PGVectorMigrationWriteRequest) error {
	if err := validateMigrationWriteRequest(request); err != nil {
		return err
	}
	if len(request.Records) == 0 {
		return nil
	}
	stagingTable := pgvectorMigrationStagingTableName(request.Table)
	if err := validateMigrationAdapterIdentifier("pgvector staging table", stagingTable); err != nil {
		return err
	}
	columns := pgvectorMigrationWriteColumns(request)
	rows, err := pgvectorMigrationCopyRows(request)
	if err != nil {
		return err
	}
	copyDB, err := w.copyDatabase(ctx)
	if err != nil {
		return err
	}
	tx, err := copyDB.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin pgvector migration copy transaction: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			if rollbackErr := tx.Rollback(context.Background()); rollbackErr != nil {
				return
			}
		}
	}()
	if err := tx.Exec(ctx, pgvectorMigrationStagingDDL(request, stagingTable)); err != nil {
		return fmt.Errorf("create pgvector migration staging table: %w", err)
	}
	if _, err := tx.CopyFrom(ctx, pgx.Identifier{stagingTable}, columns, pgx.CopyFromRows(rows)); err != nil {
		return newPGVectorCopyExecutionError(err)
	}
	if err := tx.Exec(ctx, pgvectorMigrationMergeSQL(request, stagingTable)); err != nil {
		return fmt.Errorf("merge pgvector migration staging records: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit pgvector migration copy transaction: %w", err)
	}
	committed = true
	return nil
}

func (w *pgxPGVectorMigrationWriter) ResetPGVectorMigrationRecords(ctx context.Context, table string) error {
	db, err := w.database(ctx)
	if err != nil {
		return err
	}
	if err := db.Exec(ctx, pgvectorMigrationTruncateSQL(table)); err != nil {
		return fmt.Errorf("truncate pgvector migration table %q: %w", table, err)
	}
	return nil
}

func (w *pgxPGVectorMigrationWriter) database(ctx context.Context) (pgvectorMigrationDB, error) {
	if w.db != nil {
		return w.db, nil
	}
	conn, err := pgx.Connect(ctx, w.connectionURL)
	if err != nil {
		return nil, fmt.Errorf("connect pgvector migration database: %w", err)
	}
	adapter := pgxPGVectorMigrationDB{conn: conn}
	w.db = adapter
	w.copyDB = adapter
	return w.db, nil
}

func (w *pgxPGVectorMigrationWriter) copyDatabase(ctx context.Context) (pgvectorMigrationCopyDB, error) {
	if w.copyDB != nil {
		return w.copyDB, nil
	}
	if db, ok := w.db.(pgvectorMigrationCopyDB); ok {
		w.copyDB = db
		return db, nil
	}
	conn, err := pgx.Connect(ctx, w.connectionURL)
	if err != nil {
		return nil, fmt.Errorf("connect pgvector migration database: %w", err)
	}
	adapter := pgxPGVectorMigrationDB{conn: conn}
	w.db = adapter
	w.copyDB = adapter
	return w.copyDB, nil
}

type pgxPGVectorMigrationDB struct {
	conn *pgx.Conn
}

func (db pgxPGVectorMigrationDB) Exec(ctx context.Context, sql string, args ...any) error {
	_, err := db.conn.Exec(ctx, sql, args...)
	return err
}

func (db pgxPGVectorMigrationDB) Begin(ctx context.Context) (pgvectorMigrationCopyTx, error) {
	tx, err := db.conn.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return pgxPGVectorMigrationTx{tx: tx}, nil
}

type pgxPGVectorMigrationTx struct {
	tx pgx.Tx
}

func (tx pgxPGVectorMigrationTx) Exec(ctx context.Context, sql string, args ...any) error {
	_, err := tx.tx.Exec(ctx, sql, args...)
	return err
}

func (tx pgxPGVectorMigrationTx) CopyFrom(ctx context.Context, tableName pgx.Identifier, columnNames []string, rowSrc pgx.CopyFromSource) (int64, error) {
	return tx.tx.CopyFrom(ctx, tableName, columnNames, rowSrc)
}

func (tx pgxPGVectorMigrationTx) Commit(ctx context.Context) error {
	return tx.tx.Commit(ctx)
}

func (tx pgxPGVectorMigrationTx) Rollback(ctx context.Context) error {
	return tx.tx.Rollback(ctx)
}

func pgvectorMigrationMappedUpsertSQL(request PGVectorMigrationWriteRequest) string {
	columns := pgvectorMigrationWriteColumns(request)
	quotedColumns := make([]string, len(columns))
	placeholders := make([]string, len(columns))
	assignments := make([]string, 0, len(columns)-1)
	for index, column := range columns {
		quoted := quotePGVectorSeedIdentifier(column)
		quotedColumns[index] = quoted
		placeholder := fmt.Sprintf("$%d", index+1)
		if column == request.VectorColumn {
			placeholder += "::vector"
		} else if column == request.DynamicColumn && request.DynamicColumn != "" {
			placeholder += "::jsonb"
		}
		placeholders[index] = placeholder
		if column != request.IDColumn {
			assignments = append(assignments, fmt.Sprintf("%s = EXCLUDED.%s", quoted, quoted))
		}
	}
	return fmt.Sprintf(
		`INSERT INTO %s (%s) VALUES (%s) ON CONFLICT (%s) DO UPDATE SET %s`,
		quotePGVectorSeedIdentifier(request.Table),
		joinSQLFragments(quotedColumns),
		joinSQLFragments(placeholders),
		quotePGVectorSeedIdentifier(request.IDColumn),
		joinSQLFragments(assignments),
	)
}

func pgvectorMigrationWriteColumns(request PGVectorMigrationWriteRequest) []string {
	columns := []string{request.IDColumn, request.VectorColumn}
	for _, scalar := range request.ScalarColumns {
		columns = append(columns, scalar.TargetColumn)
	}
	if request.DynamicColumn != "" {
		columns = append(columns, request.DynamicColumn)
	}
	if request.PartitionColumn != "" {
		columns = append(columns, request.PartitionColumn)
	}
	return columns
}

func pgvectorMigrationStagingTableName(table string) string {
	return table + "_migration_staging"
}

func pgvectorMigrationStagingDDL(request PGVectorMigrationWriteRequest, stagingTable string) string {
	columns := pgvectorMigrationWriteColumns(request)
	definitions := make([]string, len(columns))
	for index, column := range columns {
		definitions[index] = quotePGVectorSeedIdentifier(column) + " TEXT"
	}
	return fmt.Sprintf(`CREATE TEMP TABLE %s (%s) ON COMMIT DROP`, quotePGVectorSeedIdentifier(stagingTable), joinSQLFragments(definitions))
}

func pgvectorMigrationMergeSQL(request PGVectorMigrationWriteRequest, stagingTable string) string {
	columns := pgvectorMigrationWriteColumns(request)
	quotedColumns := make([]string, len(columns))
	selectColumns := make([]string, len(columns))
	assignments := make([]string, 0, len(columns)-1)
	for index, column := range columns {
		quoted := quotePGVectorSeedIdentifier(column)
		quotedColumns[index] = quoted
		selectColumn := quoted
		if column == request.VectorColumn {
			selectColumn += "::vector"
		} else if column == request.DynamicColumn && request.DynamicColumn != "" {
			selectColumn += "::jsonb"
		} else if targetType := pgvectorMigrationScalarTargetType(request, column); targetType != "" {
			selectColumn += "::" + targetType
		}
		selectColumns[index] = selectColumn
		if column != request.IDColumn {
			assignments = append(assignments, fmt.Sprintf("%s = EXCLUDED.%s", quoted, quoted))
		}
	}
	return fmt.Sprintf(
		`INSERT INTO %s (%s) SELECT %s FROM %s ON CONFLICT (%s) DO UPDATE SET %s`,
		quotePGVectorSeedIdentifier(request.Table),
		joinSQLFragments(quotedColumns),
		joinSQLFragments(selectColumns),
		quotePGVectorSeedIdentifier(stagingTable),
		quotePGVectorSeedIdentifier(request.IDColumn),
		joinSQLFragments(assignments),
	)
}

func pgvectorMigrationScalarTargetType(request PGVectorMigrationWriteRequest, column string) string {
	for _, scalar := range request.ScalarColumns {
		if scalar.TargetColumn == column {
			return scalar.TargetType
		}
	}
	return ""
}

func pgvectorMigrationCopyRows(request PGVectorMigrationWriteRequest) ([][]any, error) {
	rows := make([][]any, len(request.Records))
	for index, record := range request.Records {
		args, err := pgvectorMigrationMappedArgs(record, request)
		if err != nil {
			return nil, err
		}
		rows[index] = pgvectorMigrationCopyTextRow(args)
	}
	return rows, nil
}

func pgvectorMigrationCopyTextRow(args []any) []any {
	row := make([]any, len(args))
	for index, value := range args {
		switch typed := value.(type) {
		case nil:
			row[index] = nil
		case []byte:
			row[index] = typed
		case string:
			row[index] = typed
		default:
			row[index] = fmt.Sprint(typed)
		}
	}
	return row
}

func pgvectorMigrationMappedArgs(record VectorMigrationRecord, request PGVectorMigrationWriteRequest) ([]any, error) {
	literal, err := formatPGVectorMigrationLiteral(record.Vector)
	if err != nil {
		return nil, fmt.Errorf("format pgvector migration vector for %q: %w", record.ID, err)
	}
	args := []any{record.ID, literal}
	for _, scalar := range request.ScalarColumns {
		args = append(args, record.Scalars[scalar.SourceField])
	}
	if request.DynamicColumn != "" {
		data, err := marshalPGVectorMigrationJSON(record.DynamicMetadata)
		if err != nil {
			return nil, fmt.Errorf("marshal pgvector migration dynamic metadata for %q: %w", record.ID, err)
		}
		args = append(args, data)
	}
	if request.PartitionColumn != "" {
		args = append(args, record.Partition)
	}
	return args, nil
}

func marshalPGVectorMigrationJSON(value any) ([]byte, error) {
	if value == nil {
		return []byte("{}"), nil
	}
	return json.Marshal(value)
}

func joinSQLFragments(parts []string) string {
	return strings.Join(parts, ", ")
}

func pgvectorMigrationTruncateSQL(table string) string {
	return fmt.Sprintf(`TRUNCATE TABLE %s`, quotePGVectorSeedIdentifier(table))
}

func formatPGVectorMigrationLiteral(vector []float64) (string, error) {
	return formatPGVectorSeedLiteral(vector)
}

func float32VectorToFloat64(vector []float32) []float64 {
	converted := make([]float64, len(vector))
	for index, value := range vector {
		converted[index] = float64(value)
	}
	return converted
}
