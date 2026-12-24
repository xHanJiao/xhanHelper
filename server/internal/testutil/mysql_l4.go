// Package testutil 提供仅测试使用的公共辅助（L4 MySQL 门控守卫）。
package testutil

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// L4MySQLDatabase — L4 本地 dev MySQL 门控唯一允许连接的数据库名。
const L4MySQLDatabase = "xhan_helper_test"

// ErrL4DatabaseNotAllowed — DSN 指向非白名单数据库（拒绝空/prod/xhan_helper/dev 其它库）。
var ErrL4DatabaseNotAllowed = errors.New("l4 mysql: database not allowed")

// ValidateL4MySQLDBName 校验当前连接数据库名只允许白名单 xhan_helper_test。
func ValidateL4MySQLDBName(name string) error {
	if strings.ToLower(strings.TrimSpace(name)) != L4MySQLDatabase {
		return fmt.Errorf("%w: %q (only %s allowed)", ErrL4DatabaseNotAllowed, name, L4MySQLDatabase)
	}
	return nil
}

// OpenL4MySQL 打开门控 L4 MySQL 连接：未设置 XHAN_MYSQL_TEST_DSN 时 Skip；
// 连接后按 SELECT DATABASE() 白名单校验（只允许 xhan_helper_test），否则 Fatal。
func OpenL4MySQL(t testing.TB) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("XHAN_MYSQL_TEST_DSN")
	if strings.TrimSpace(dsn) == "" {
		t.Skip("XHAN_MYSQL_TEST_DSN 未设置，跳过 L4 MySQL 验证")
	}
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("open mysql: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("mysql sql.DB: %v", err)
	}
	if err := sqlDB.Ping(); err != nil {
		t.Fatalf("ping mysql: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	sqlDB.SetMaxOpenConns(10)
	var name string
	if err := db.Raw("SELECT DATABASE()").Scan(&name).Error; err != nil {
		t.Fatalf("select database(): %v", err)
	}
	if err := ValidateL4MySQLDBName(name); err != nil {
		t.Fatalf("%v", err)
	}
	return db
}
