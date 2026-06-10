package main

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/h3xwave/vdb-guardian/internal/version"
)

// knownVDBGCommands lists every subcommand name that main dispatches via an
// explicit equality check on os.Args[1], in the same order as the dispatch
// blocks below. The list backs isKnownVDBGCommand and the unknown-command
// error message, so any new dispatch block added to main must also register
// its command name here (a unit test in main_test.go enforces this pairing).
// The "--version" flag is handled separately and is not part of this list.
//
// knownVDBGCommands 按下方 dispatch 分支的顺序，列出 main 通过 os.Args[1]
// 全等匹配分发的全部子命令名。该清单支撑 isKnownVDBGCommand 的判定逻辑
// 以及未知命令错误提示中的可用命令列表；在 main 中新增 dispatch 分支时
// 必须同步注册命令名（main_test.go 中的单元测试会强制校验两者一致）。
// "--version" 标志单独处理，不属于本清单。
var knownVDBGCommands = []string{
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

// isKnownVDBGCommand reports whether name is a subcommand registered in
// knownVDBGCommands, meaning main has a dispatch block for it. main uses it
// after all dispatch blocks to distinguish an unknown (for example
// misspelled) subcommand, which must fail with exit code 2 so CI pipelines
// cannot silently skip a verification gate, from internal registry drift.
// Matching is exact and case-sensitive; the empty string is never a command.
//
// isKnownVDBGCommand 判断 name 是否为 knownVDBGCommands 中注册的子命令，
// 即 main 中存在对应 dispatch 分支的命令。main 在所有 dispatch 分支之后
// 用它区分两种情况：未知（例如拼写错误的）子命令必须以退出码 2 失败，
// 防止 CI 流水线因拼错命令而静默跳过验证门禁；以及内部清单漂移。
// 匹配为全等且大小写敏感，空字符串永远不是合法命令。
func isKnownVDBGCommand(name string) bool {
	return slices.Contains(knownVDBGCommands, name)
}

// main is the CLI entrypoint for local and automation-driven vdb-guardian usage.
// The initial scaffold supports version output so operators can verify that the
// binary and repository are wired correctly before connector commands are added.
//
// main 是 vdb-guardian 的命令行 (CLI) 入口点，供本地调试或自动化脚本调用。
// 最初的脚手架仅支持输出版本信息，以便操作人员在添加连接器相关命令之前，
// 就能提前验证二进制文件和代码仓库是否已正确关联。
func main() {
	info := version.Info()
	if len(os.Args) > 1 && os.Args[1] == "--version" {
		fmt.Printf("%s %s\n", info.Name, info.Version)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "offline-verify" {
		if err := runOfflineVerifyCommand(context.Background(), os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "offline-verify failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "run-offline-pipeline" {
		if err := runOfflinePipelineCommand(context.Background(), os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "run-offline-pipeline failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "generate-synthetic-fixture" {
		if err := runGenerateSyntheticFixture(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "generate-synthetic-fixture failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "seed-pgvector" {
		if err := runSeedPGVectorCommand(context.Background(), os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "seed-pgvector failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "seed-milvus" {
		if err := runSeedMilvusCommand(context.Background(), os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "seed-milvus failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "search-milvus" {
		if err := runSearchMilvusCommand(context.Background(), os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "search-milvus failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "search-pgvector" {
		if err := runSearchPGVectorCommand(context.Background(), os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "search-pgvector failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "build-pgvector-artifact" {
		if err := runPGVectorArtifactCommand(context.Background(), os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "build-pgvector-artifact failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "build-milvus-artifact" {
		if err := runMilvusArtifactCommand(context.Background(), os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "build-milvus-artifact failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "compare-artifacts" {
		if err := runCompareArtifactsCommand(context.Background(), os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "compare-artifacts failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "compare-full-records" {
		if err := runCompareFullRecordsCommand(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "compare-full-records failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "reconcile-target" {
		if err := runReconcileTargetCommand(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "reconcile-target failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "cleanup-target-stale" {
		if err := runCleanupTargetStaleCommand(context.Background(), os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "cleanup-target-stale failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "build-milvus-record-artifact" {
		if err := runBuildMilvusRecordArtifactCommand(context.Background(), os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "build-milvus-record-artifact failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "build-pgvector-record-artifact" {
		if err := runBuildPGVectorRecordArtifactCommand(context.Background(), os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "build-pgvector-record-artifact failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "inspect-milvus" {
		if err := runInspectMilvusCommand(context.Background(), os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "inspect-milvus failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "plan-pgvector-schema" {
		if err := runPlanPGVectorSchemaCommand(os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "plan-pgvector-schema failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "compare-schema-plans" {
		if err := runCompareSchemaPlansCommand(os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "compare-schema-plans failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "map-migration-records" {
		if err := runMapMigrationRecordsCommand(os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "map-migration-records failed: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if len(os.Args) > 1 && os.Args[1] == "compare-applied-schema" {
		if err := runCompareAppliedSchemaCommand(os.Args[2:], os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "compare-applied-schema failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "inspect-pgvector-schema" {
		if err := runInspectPGVectorSchemaCommand(context.Background(), os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "inspect-pgvector-schema: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "apply-pgvector-schema" {
		if err := runApplyPGVectorSchemaCommand(context.Background(), os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "apply-pgvector-schema failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "plan-artifact-retention" {
		if err := runPlanArtifactRetentionCommand(context.Background(), os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "plan-artifact-retention failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "cleanup-artifacts" {
		if err := runCleanupArtifactsCommand(context.Background(), os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "cleanup-artifacts failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "migrate" {
		if err := runMigrateCommand(context.Background(), os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "migrate failed: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "migrate-and-verify" {
		if err := runMigrateAndVerifyCommand(context.Background(), os.Args[2:]); err != nil {
			fmt.Fprintf(os.Stderr, "migrate-and-verify failed: %v\n", err)
			os.Exit(1)
		}
		return
	}

	if len(os.Args) > 1 {
		name := os.Args[1]
		if !isKnownVDBGCommand(name) {
			fmt.Fprintf(os.Stderr, "unknown command %q\n", name)
			fmt.Fprintf(os.Stderr, "available commands: --version, %s\n", strings.Join(knownVDBGCommands, ", "))
			os.Exit(2)
		}
		// Every command in knownVDBGCommands must be handled by a dispatch
		// block above, each of which returns. Reaching this point means the
		// registry and the dispatch blocks drifted apart, which must fail
		// loudly instead of printing the banner with a success exit code.
		fmt.Fprintf(os.Stderr, "internal error: command %q is registered but has no dispatch handler\n", name)
		os.Exit(2)
	}
	fmt.Printf("%s: enterprise vector database migration verifier\n", info.Name)
}
