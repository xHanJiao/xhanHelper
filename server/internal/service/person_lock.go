package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"go.uber.org/zap"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"

	"xhan-helper/internal/logging"
)

// ErrPersonLockBusy 拿不到用户级人物写入锁（MySQL GET_LOCK 超时）。
var ErrPersonLockBusy = errors.New("person user lock busy")

// personLockTimeoutSeconds — MySQL GET_LOCK 等待秒数。
const personLockTimeoutSeconds = 5

// personUserMutexes — 进程内 per-user 互斥（SQLite 与 MySQL 都先拿它，避免同进程自旋）。
var personUserMutexes sync.Map // userID -> *sync.Mutex

func personUserMutex(userID string) *sync.Mutex {
	v, _ := personUserMutexes.LoadOrStore(userID, &sync.Mutex{})
	return v.(*sync.Mutex)
}

// IsMySQLDB 判断底层是否是 MySQL 驱动。
func IsMySQLDB(db *gorm.DB) bool {
	if db == nil {
		return false
	}
	_, ok := db.Dialector.(*mysql.Dialector)
	return ok
}

// WithPersonUserLock 所有人物写入口按用户串行：进程内 per-user mutex + MySQL 连接级 GET_LOCK 兜底。
// 固定一条 *sql.Conn 上加锁/解锁；拿不到 MySQL 锁返回 ErrPersonLockBusy（可重试，不静默）。
// SQLite（test/local）只有进程内互斥。
func WithPersonUserLock(ctx context.Context, db *gorm.DB, userID string, fn func() error) error {
	if userID == "" {
		return errors.New("person lock: user id is empty")
	}
	mu := personUserMutex(userID)
	mu.Lock()
	defer mu.Unlock()

	if !IsMySQLDB(db) {
		return fn()
	}
	sqlDB, err := db.DB()
	if err != nil {
		return fmt.Errorf("person lock: get sql db: %w", err)
	}
	// 固定单条连接执行加锁/解锁（GET_LOCK 是连接级锁，连接池不保证同连接）。
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return fmt.Errorf("person lock: acquire conn: %w", err)
	}
	defer func() {
		if cerr := conn.Close(); cerr != nil {
			logging.L().Warn("[person] close lock conn failed", zap.Error(cerr))
		}
	}()
	lockName := "person:" + userID
	var got sql.NullInt64
	if err := conn.QueryRowContext(ctx, "SELECT GET_LOCK(?, ?)", lockName, personLockTimeoutSeconds).Scan(&got); err != nil {
		return fmt.Errorf("person lock: GET_LOCK: %w", err)
	}
	if !got.Valid || got.Int64 != 1 {
		return ErrPersonLockBusy
	}
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		var released sql.NullInt64
		if err := conn.QueryRowContext(releaseCtx, "SELECT RELEASE_LOCK(?)", lockName).Scan(&released); err != nil {
			logging.L().Warn("[person] RELEASE_LOCK failed", zap.Error(err))
		}
	}()
	return fn()
}
