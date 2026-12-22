package interface_executor

import (
	"testing"
)

func TestComputeNextIncrementalCursor(t *testing.T) {
	batch := []map[string]interface{}{
		{"id": uint64(10)},
		{"id": uint64(250)},
		{"id": uint64(120)},
	}
	next, advanced := computeNextIncrementalCursor(batch, "id", int64(0))
	if !advanced {
		t.Fatalf("expected cursor to advance")
	}
	if next != uint64(250) {
		t.Fatalf("expected uint64(250), got %T(%v)", next, next)
	}

	// Same value should not advance
	_, advanced = computeNextIncrementalCursor(batch, "id", uint64(250))
	if advanced {
		t.Fatalf("expected cursor not to advance when max <= prev")
	}
}

func TestFieldMapperMySQLTypeConversions(t *testing.T) {
	fm := NewFieldMapper()

	if got := fm.convertValueByDataType(uint64(9876543210), "bigint", "id", false); got != int64(9876543210) {
		t.Fatalf("expected int64(9876543210), got %T(%v)", got, got)
	}
	if got := fm.convertValueByDataType(int64(1), "tinyint", "status", false); got != int64(1) {
		t.Fatalf("expected int64(1), got %T(%v)", got, got)
	}
	if got := fm.convertValueByDataType("{\"a\":1}", "longtext", "content", false); got != "{\"a\":1}" {
		t.Fatalf("unexpected longtext conversion: %v", got)
	}
	if got := fm.convertValueByDataType("", "jsonb", "payload", false); got != nil {
		t.Fatalf("expected empty jsonb to become nil, got %v", got)
	}
}
