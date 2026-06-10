package connectors

import (
	"reflect"
	"strings"
	"testing"

	"github.com/milvus-io/milvus-sdk-go/v2/entity"
)

// TestStringIDsFromMilvusColumnConvertsInt64PrimaryKeyColumn guards the most
// common Milvus deployment shape: collections with AutoID Int64 primary keys.
//
// The SDK's *entity.ColumnInt64 does not implement GetAsString (the ColumnBase
// fallback returns "conversion between fixed-type column not support"), so the
// connector must fall back to GetAsInt64 and format the value in base 10.
func TestStringIDsFromMilvusColumnConvertsInt64PrimaryKeyColumn(t *testing.T) {
	idColumn := entity.NewColumnInt64("id", []int64{1, 2, 42, -7})

	ids, err := stringIDsFromMilvusColumn(idColumn)
	if err != nil {
		t.Fatalf("stringIDsFromMilvusColumn returned error for Int64 column: %v", err)
	}
	expected := []string{"1", "2", "42", "-7"}
	if !reflect.DeepEqual(ids, expected) {
		t.Fatalf("expected ids %v, got %v", expected, ids)
	}
}

// TestStringIDsFromMilvusColumnPreservesVarCharPrimaryKeyColumn is the
// regression guard for the original string-key path: VarChar ID columns must
// keep flowing through GetAsString unchanged.
func TestStringIDsFromMilvusColumnPreservesVarCharPrimaryKeyColumn(t *testing.T) {
	idColumn := entity.NewColumnVarChar("id", []string{"doc-1", "doc-2"})

	ids, err := stringIDsFromMilvusColumn(idColumn)
	if err != nil {
		t.Fatalf("stringIDsFromMilvusColumn returned error for VarChar column: %v", err)
	}
	expected := []string{"doc-1", "doc-2"}
	if !reflect.DeepEqual(ids, expected) {
		t.Fatalf("expected ids %v, got %v", expected, ids)
	}
}

// TestStringIDsFromMilvusColumnWrapsErrorWhenColumnSupportsNeitherConversion
// verifies the error path: a column type that implements neither GetAsString
// nor GetAsInt64 (for example a float column used as an ID field) must surface
// a wrapped error carrying the row index context.
func TestStringIDsFromMilvusColumnWrapsErrorWhenColumnSupportsNeitherConversion(t *testing.T) {
	idColumn := entity.NewColumnFloat("id", []float32{1.5})

	_, err := stringIDsFromMilvusColumn(idColumn)
	if err == nil {
		t.Fatalf("expected error for column without string or int64 conversion")
	}
	if !strings.Contains(err.Error(), "read milvus id at index 0") {
		t.Fatalf("expected error to carry index context, got: %v", err)
	}
}

// TestStringIDsFromMilvusColumnRejectsNilColumn verifies the missing-ID-field
// guard so search results without the configured ID column fail loudly instead
// of producing empty identifier lists.
func TestStringIDsFromMilvusColumnRejectsNilColumn(t *testing.T) {
	_, err := stringIDsFromMilvusColumn(nil)
	if err == nil {
		t.Fatalf("expected error for nil id column")
	}
}
