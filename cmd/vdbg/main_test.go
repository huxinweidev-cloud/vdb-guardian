package main

import (
	"slices"
	"testing"
)

// expectedDispatchedVDBGCommands lists every subcommand name that main
// currently dispatches via an explicit equality check on os.Args[1]. The list
// intentionally mirrors the dispatch blocks in main.go in their source order
// so that any drift between the dispatch table and knownVDBGCommands is caught
// by TestKnownVDBGCommandsMatchExpectedDispatchSet. The "--version" flag is a
// binary-level flag rather than a subcommand and is therefore excluded.
//
// expectedDispatchedVDBGCommands 按 main.go 中 if 分支的源码顺序，逐一列出
// main 通过 os.Args[1] 全等匹配分发的全部子命令名。该清单刻意与 dispatch
// 表保持镜像关系，一旦 knownVDBGCommands 与实际 dispatch 出现漂移，
// TestKnownVDBGCommandsMatchExpectedDispatchSet 会立即失败。"--version"
// 属于二进制级别的标志而非子命令，因此不在此清单内。
var expectedDispatchedVDBGCommands = []string{
	"offline-verify",
	"run-offline-pipeline",
	"generate-synthetic-fixture",
	"seed-pgvector",
	"seed-milvus",
	"search-milvus",
	"search-pgvector",
	"build-pgvector-artifact",
	"build-milvus-artifact",
	"compare-artifacts",
	"compare-full-records",
	"reconcile-target",
	"cleanup-target-stale",
	"build-milvus-record-artifact",
	"build-pgvector-record-artifact",
	"inspect-milvus",
	"plan-pgvector-schema",
	"compare-schema-plans",
	"map-migration-records",
	"compare-applied-schema",
	"inspect-pgvector-schema",
	"apply-pgvector-schema",
	"plan-artifact-retention",
	"cleanup-artifacts",
	"migrate",
	"migrate-and-verify",
}

// TestIsKnownVDBGCommandReturnsTrueForAllDispatchedCommands verifies that
// every subcommand main actually dispatches is recognized by
// isKnownVDBGCommand, so a recognized command can never be misreported as
// unknown by the fallthrough branch at the end of main.
func TestIsKnownVDBGCommandReturnsTrueForAllDispatchedCommands(t *testing.T) {
	for _, name := range expectedDispatchedVDBGCommands {
		if !isKnownVDBGCommand(name) {
			t.Errorf("isKnownVDBGCommand(%q) = false, want true: command is dispatched by main", name)
		}
	}
}

// TestIsKnownVDBGCommandReturnsFalseForUnknownNames verifies that misspelled,
// empty, differently cased, or whitespace-polluted names are rejected, so the
// unknown-command branch in main exits with a non-zero status instead of
// silently printing the banner (the original P1 defect).
func TestIsKnownVDBGCommandReturnsFalseForUnknownNames(t *testing.T) {
	cases := []struct {
		label string
		name  string
	}{
		{label: "misspelled migrate", name: "migrte"},
		{label: "misspelled migrate-and-verify", name: "migrate-and-verfy"},
		{label: "misspelled offline-verify", name: "offline-verfy"},
		{label: "empty string", name: ""},
		{label: "uppercase variant", name: "MIGRATE"},
		{label: "leading whitespace", name: " migrate"},
		{label: "trailing whitespace", name: "migrate "},
		{label: "space instead of hyphen", name: "seed pgvector"},
		{label: "completely unknown name", name: "frobnicate"},
	}
	for _, tc := range cases {
		if isKnownVDBGCommand(tc.name) {
			t.Errorf("isKnownVDBGCommand(%q) = true, want false (%s)", tc.name, tc.label)
		}
	}
}

// TestKnownVDBGCommandsMatchExpectedDispatchSet asserts that the package-level
// knownVDBGCommands registry contains exactly the subcommands dispatched by
// main: no missing entries, no extras, and no duplicates. This is the guard
// that keeps the unknown-command detection in sync with the real dispatch
// blocks whenever a subcommand is added or removed.
func TestKnownVDBGCommandsMatchExpectedDispatchSet(t *testing.T) {
	seen := make(map[string]bool, len(knownVDBGCommands))
	for _, name := range knownVDBGCommands {
		if seen[name] {
			t.Errorf("knownVDBGCommands contains duplicate entry %q", name)
		}
		seen[name] = true
		if !slices.Contains(expectedDispatchedVDBGCommands, name) {
			t.Errorf("knownVDBGCommands contains %q which is not dispatched by main", name)
		}
	}
	for _, name := range expectedDispatchedVDBGCommands {
		if !seen[name] {
			t.Errorf("knownVDBGCommands is missing dispatched command %q", name)
		}
	}
	if len(knownVDBGCommands) != len(expectedDispatchedVDBGCommands) {
		t.Errorf("knownVDBGCommands has %d entries, want %d", len(knownVDBGCommands), len(expectedDispatchedVDBGCommands))
	}
}
