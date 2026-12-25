// entity-gc — 清理历史遗留的孤儿派生数据。
//
// bug 017 之前的删除路径只做 SoftDelete，不清理派生数据，于是留下孤儿：
// 笔记的全文向量行 + 版本快照、记忆的全文向量行。本工具一次性清扫，幂等。
//
// 用法:
//
//	APP_ENV=prod ./entity-gc            # dry-run，只统计
//	APP_ENV=prod ./entity-gc --write    # 落库
//
// 建议先停服务再跑：进程内向量库会持有旧向量直到重启，统计与删除之间也可能有增量。
package main

import (
	"flag"
	"fmt"
	"os"

	"go.uber.org/zap"

	"xhan-helper/internal/app"
	"xhan-helper/internal/config"
	"xhan-helper/internal/entitygc"
	"xhan-helper/internal/logging"
)

func main() {
	if err := logging.Init(); err != nil {
		fmt.Fprintln(os.Stderr, "init logging:", err)
		os.Exit(1)
	}

	write := flag.Bool("write", false, "真正删除（默认只统计）")
	purgeCancelled := flag.Bool("purge-cancelled", false, "硬删所有取消态笔记及其派生数据（chunk/向量/版本）")
	purgeLegacyThemes := flag.Bool("purge-legacy-themes", false, "清理旧主题系统残留（theme_states / 向量 / chunk / concept）")

	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, `entity-gc — 清理孤儿派生数据 / 硬删取消态笔记 / 清理旧主题残留

用法:
  entity-gc [flags]

Flags:
`)
		flag.PrintDefaults()
		fmt.Fprintf(os.Stderr, `
示例:
  entity-gc                        # dry-run，只统计孤儿
  entity-gc --write                # 落库清理孤儿
  entity-gc --purge-cancelled      # dry-run，统计待硬删的取消态笔记
  entity-gc --purge-cancelled --write   # 硬删取消态笔记 + 派生数据
  entity-gc --purge-legacy-themes       # dry-run，统计旧主题残留
  entity-gc --purge-legacy-themes --write   # 清理旧主题残留
`)
	}
	flag.Parse()

	cfg, err := config.Load()
	if err != nil {
		logging.L().Fatal("load config", zap.Error(err))
	}

	db := app.InitDB(cfg)

	// 破坏性护栏：--write 时回显解析后的 DB 路径，prod 库需显式 CONFIRM_PROD=yes。
	if *write {
		config.GuardProdWrite(cfg.DB.Database)
	}

	if *purgeLegacyThemes {
		sum, err := entitygc.PurgeLegacyThemes(db, entitygc.Options{Write: *write})
		if err != nil {
			logging.L().Fatal("entity-gc purge-legacy-themes", zap.Error(err))
		}
		mode := "dry-run（未落库）"
		if *write {
			mode = "已落库"
		}
		logging.L().Info("[entity-gc] 完成",
			zap.String("mode", mode),
			zap.Int64("themes", sum.Themes),
			zap.Int64("theme_vectors", sum.ThemeVectors),
			zap.Int64("chunk_vectors", sum.ChunkVectors),
			zap.Int64("chunk_rows", sum.ChunkRows),
			zap.Int64("concepts", sum.Concepts))
		return
	}

	if *purgeCancelled {
		n, err := entitygc.PurgeCancelledNotes(db, entitygc.Options{Write: *write})
		if err != nil {
			logging.L().Fatal("entity-gc purge-cancelled", zap.Error(err))
		}
		mode := "dry-run（未落库）"
		if *write {
			mode = "已落库"
		}
		logging.L().Info("[entity-gc] 完成", zap.String("mode", mode), zap.Int("cancelled_notes", n))
		return
	}

	sum, err := entitygc.Run(db, entitygc.Options{Write: *write})
	if err != nil {
		logging.L().Fatal("entity-gc", zap.Error(err))
	}
	mode := "dry-run（未落库）"
	if *write {
		mode = "已落库"
	}
	logging.L().Info("[entity-gc] 完成",
		zap.String("mode", mode),
		zap.Int("soft_deleted_notes", sum.SoftDeletedNotes),
		zap.Int("note_embeddings", sum.NoteEmbeddings),
		zap.Int("memory_embeddings", sum.MemoryEmbeddings),
		zap.Int64("note_versions", sum.NoteVersions))
}
