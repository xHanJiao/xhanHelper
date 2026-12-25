package config

import (
	"os"
	"strings"

	"go.uber.org/zap"

	"xhan-helper/internal/logging"
)

// GuardProdWrite 破坏性写入前的护栏：回显解析后的 DB 路径；若疑似 prod 库
// （路径既不含 "-dev" 也不含 "_test"）则要求 CONFIRM_PROD=yes，否则退出。
//
// 本地 prod 库 = ~/Library/Application Support/xhanHelper/xhan_helper.db；
// dev 沙盒 = .../xhanHelper-dev/...（判据：路径带 "-dev"）；MySQL dev 库名带 "_test"。
// 供运维工具（entity-gc / profile-rebuild）统一调用，避免各写一份、口径漂移。
func GuardProdWrite(dbPath string) {
	logging.L().Info("[prodguard] --write 目标 DB", zap.String("db_path", dbPath))
	if strings.Contains(dbPath, "-dev") || strings.Contains(dbPath, "_test") {
		return
	}
	if os.Getenv("CONFIRM_PROD") == "yes" {
		logging.L().Info("[prodguard] 已确认 CONFIRM_PROD=yes，继续写入（疑似 prod 库）", zap.String("db_path", dbPath))
		return
	}
	logging.L().Fatal("[prodguard] 目标疑似 prod 库（路径不含 -dev），禁止误操作；确认无误请加 CONFIRM_PROD=yes 重跑",
		zap.String("db_path", dbPath))
}
