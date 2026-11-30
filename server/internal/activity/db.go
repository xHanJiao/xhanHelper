package activity

import (
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

// schemaVersion 与附表 B 的 meta.schema_version 对齐；字段演进时 +1。
const schemaVersion = 1

// Store 是 events.db 的连接与元数据入口，同时持有唯一 emit 入口。
type Store struct {
	db            *gorm.DB
	em            *Emitter
	watermarkMode string // 上传接口水位口径：WatermarkTime（默认）/ WatermarkSegment；仅启动期设置一次，运行期只读

	// writeMu 是 events.db 的写闸。SQLite 同库同时只允许一个写事务，故所有写路径
	// （emit 刷盘、客户端上报 IngestBatch、重建/清理）一律持**写锁**串行化——不再用读锁：
	// 读锁会让 emit flush 与 IngestBatch 并发写，靠 busy_timeout=5000 兜底重试，高频时偶发丢批。
	// Recompute/Cleanup 另加 em.pause()（见各自实现），避免它们持锁期间 flush 空转把队列撑满。
	writeMu sync.RWMutex
}

// DBPath 返回与主库同目录的 events.db 路径。
func DBPath(mainDBPath string) string {
	return filepath.Join(filepath.Dir(mainDBPath), "events.db")
}

// Open 打开（或创建）events.db：建表、设 pragma、预置 meta。
// 只在采集开关打开时调用；enabled 记进 meta，让"这台采没采"可查。
func Open(path string, enabled bool) (*Store, error) {
	// 目录不存在时 SQLite 建不了库：先建（云端 data/ 不一定存在，events.db 不走主库路径逻辑）。
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("events.db create dir %s: %w", dir, err)
		}
	}
	// pragma 写进 DSN，保证连接池里每条连接都是 WAL + NORMAL。
	// 用纯 Go 驱动（glebarez/modernc）的 _pragma 语法：云端 Linux 交叉编译 CGO 默认关闭，
	// mattn/go-sqlite3 在 !cgo 下打不开库，故 activity 全程走纯 Go 驱动。
	// wal_autocheckpoint 默认 1000 页（约 4MB），全量重算时一天要 checkpoint 几十次；
	// 抬到 20000 页（约 78MB）让 checkpoint 合并成少量大写入，重算后再显式 TRUNCATE 一次。
	dsn := path + "?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)" +
		"&_pragma=wal_autocheckpoint(20000)"
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		return nil, fmt.Errorf("open events.db %s: %w", path, err)
	}

	for _, stmt := range splitStatements(schemaDDL) {
		if err := db.Exec(stmt).Error; err != nil {
			return nil, fmt.Errorf("events.db create schema: %w", err)
		}
	}

	s := &Store{db: db, watermarkMode: WatermarkTime}
	if err := s.seedMeta(enabled); err != nil {
		return nil, err
	}
	s.em = startEmitter(s)
	return s, nil
}

// OpenReadOnly 以只读方式打开已存在的 events.db：不建表、不 seed、不起 emitter。
// 供 -activity-status 使用——状态检查必须能和正在运行的重建并存，不能抢写锁。
func OpenReadOnly(path string) (*Store, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("events.db 不存在: %w", err)
	}
	// mode=ro 让 SQLite 在文件层也走只读打开；路径走 URI 形式以处理空格等字符。
	dsn := (&url.URL{Scheme: "file", Path: path}).String() + "?mode=ro&_pragma=busy_timeout(5000)"
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	if err != nil {
		return nil, fmt.Errorf("open events.db %s (read-only): %w", path, err)
	}
	return &Store{db: db, watermarkMode: WatermarkTime}, nil
}

// SetWatermarkMode 设置上传接口水位口径（仅接受 WatermarkTime / WatermarkSegment）。
// 由启动装配按 activity.watermark_mode 注入一次；默认 time。未知非空值记日志后回落 time（不静默）。
func (s *Store) SetWatermarkMode(mode string) {
	if mode == WatermarkSegment {
		s.watermarkMode = WatermarkSegment
		return
	}
	if mode != "" && mode != WatermarkTime {
		log.Printf("[activity] 未知 watermark_mode=%q，回落 time", mode)
	}
	s.watermarkMode = WatermarkTime
}

// WatermarkMode 返回当前水位口径。
func (s *Store) WatermarkMode() string {
	if s == nil || s.watermarkMode == "" {
		return WatermarkTime
	}
	return s.watermarkMode
}

// seedMeta 预置版本键；INSERT OR IGNORE，重复 Open 不覆盖已有值。
func (s *Store) seedMeta(enabled bool) error {
	defaults := map[string]string{
		"schema_version":         strconv.Itoa(schemaVersion),
		"rule_version":           "1",
		"threshold_version":      "1",
		"normalize_rule_version": "1",
		"last_recompute_at":      "",
		"dirty_days":             "[]",
		"activity.enabled":       strconv.FormatBool(enabled),
	}
	now := time.Now().UTC().Format(time.RFC3339)
	for k, v := range defaults {
		if err := s.db.Exec(
			`INSERT OR IGNORE INTO meta("key", value, updated_at) VALUES(?, ?, ?)`,
			k, v, now,
		).Error; err != nil {
			return fmt.Errorf("events.db seed meta %s: %w", k, err)
		}
	}
	return nil
}

// GetMeta 读取 meta 值；键不存在时返回空串、false。
func (s *Store) GetMeta(key string) (string, bool, error) {
	var row struct {
		Value string
	}
	err := s.db.Raw(`SELECT value FROM meta WHERE "key" = ?`, key).Scan(&row).Error
	if err != nil {
		return "", false, fmt.Errorf("events.db get meta %s: %w", key, err)
	}
	if row.Value == "" {
		return "", false, nil
	}
	return row.Value, true, nil
}

// SetMeta 写入（或更新）meta 值。
func (s *Store) SetMeta(key, value string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	err := s.db.Exec(
		`INSERT INTO meta("key", value, updated_at) VALUES(?, ?, ?)
		 ON CONFLICT("key") DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, value, now,
	).Error
	if err != nil {
		return fmt.Errorf("events.db set meta %s: %w", key, err)
	}
	return nil
}

// Close 停止 emit 入口（刷完队列）后关闭底层连接。
func (s *Store) Close() error {
	if s.em != nil {
		s.em.close()
	}
	sqlDB, err := s.db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

// checkpointWAL 把 WAL 合并回主库并截断 WAL 文件。
// 只在大批量写（重算/清理）之后调用：checkpoint 是 IO 优化，失败或仍有读者占用
// 都不影响派生数据正确性，因此只记日志、不向上抛。
func (s *Store) checkpointWAL() {
	var row struct {
		Busy         int
		Log          int
		Checkpointed int
	}
	if err := s.db.Raw(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&row).Error; err != nil {
		log.Printf("[activity] wal_checkpoint 失败: %v", err)
		return
	}
	// 成功也打一行：真机只能靠这条日志确认 TRUNCATE 确实执行了（busy=1 表示有读者，本次未截断，
	// 下次重算前还会再 checkpoint，不阻塞）。
	log.Printf("[activity] wal_checkpoint busy=%d log=%d checkpointed=%d", row.Busy, row.Log, row.Checkpointed)
}

// Emit 投递一条事件（服务端唯一入口，见 emit.go）。
func (s *Store) Emit(ev Event) {
	if s.em == nil {
		return
	}
	s.em.Emit(ev)
}

// Flush 立即刷队列，关键里程碑可调。
func (s *Store) Flush() {
	if s.em != nil {
		s.em.Flush()
	}
}

// DB 暴露底层连接，供同进程内的派生期与测试使用。
func (s *Store) DB() *gorm.DB { return s.db }
