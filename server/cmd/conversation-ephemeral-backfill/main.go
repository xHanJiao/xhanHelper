// conversation-ephemeral-backfill — 按 Go 逐行解析 conversations.extra 回填 is_ephemeral 列（幂等）。
// 发布窗口内先跑一次（person-build 前），部署新版本后再跑一次收敛旧代码写入差异。
//
// 用法:
//
//	APP_ENV=prod go run ./cmd/conversation-ephemeral-backfill
package main

import (
	"context"
	"fmt"
	"os"

	"go.uber.org/zap"

	"xhan-helper/internal/app"
	"xhan-helper/internal/config"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/service"
)

func main() {
	if err := logging.Init(); err != nil {
		fmt.Fprintln(os.Stderr, "init logging:", err)
		os.Exit(1)
	}
	cfg, err := config.Load()
	if err != nil {
		logging.L().Fatal("load config", zap.Error(err))
	}
	config.GuardProdWrite(cfg.DB.Database)
	db := app.InitDB(cfg)
	ctx := context.Background()
	scanned, updated, err := service.BackfillIsEphemeral(ctx, db)
	if err != nil {
		logging.L().Fatal("backfill is_ephemeral", zap.Error(err))
	}
	fmt.Printf("conversation-ephemeral-backfill: scanned=%d updated=%d\n", scanned, updated)
	logging.L().Info("backfill is_ephemeral done", zap.Int64("scanned", scanned), zap.Int64("updated", updated))
}
