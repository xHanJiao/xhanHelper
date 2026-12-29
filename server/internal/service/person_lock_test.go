package service

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"

	"xhan-helper/internal/logging/logtest"
	"xhan-helper/internal/model"
)

// ==================== 内存 MySQL 锁测试驱动 ====================

type peFakeLockState struct {
	mu           sync.Mutex
	events       []string
	getLockVals  []driver.Value // 依次返回；耗尽后默认 1
	getLockErr   error
	releaseErr   error
	closeErr     error
	getLockCalls int
	releaseCalls int
	openConns    int
	closedConns  int
}

func (s *peFakeLockState) record(ev string) {
	s.mu.Lock()
	s.events = append(s.events, ev)
	s.mu.Unlock()
}

func (s *peFakeLockState) snapshotEvents() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.events...)
}

type peFakeLockDriver struct{ state *peFakeLockState }

func (d *peFakeLockDriver) Open(name string) (driver.Conn, error) {
	d.state.mu.Lock()
	d.state.openConns++
	d.state.mu.Unlock()
	return &peFakeLockConn{state: d.state}, nil
}

type peFakeLockConn struct{ state *peFakeLockState }

func (c *peFakeLockConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("fake lock driver: prepare unsupported")
}
func (c *peFakeLockConn) Begin() (driver.Tx, error) {
	return nil, errors.New("fake lock driver: begin unsupported")
}
func (c *peFakeLockConn) Close() error {
	c.state.mu.Lock()
	c.state.closedConns++
	err := c.state.closeErr
	c.state.mu.Unlock()
	return err
}

func (c *peFakeLockConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	s := c.state
	q := strings.TrimSpace(query)
	argStr := make([]string, 0, len(args))
	for _, a := range args {
		argStr = append(argStr, fmt.Sprintf("%v", a.Value))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case strings.Contains(strings.ToUpper(q), "GET_LOCK"):
		s.getLockCalls++
		s.events = append(s.events, "get_lock:"+strings.Join(argStr, ","))
		if s.getLockErr != nil {
			return nil, s.getLockErr
		}
		val := driver.Value(int64(1))
		if len(s.getLockVals) > 0 {
			val = s.getLockVals[0]
			s.getLockVals = s.getLockVals[1:]
		}
		return &peFakeLockRows{cols: []string{"got"}, vals: []driver.Value{val}}, nil
	case strings.Contains(strings.ToUpper(q), "RELEASE_LOCK"):
		s.releaseCalls++
		s.events = append(s.events, "release_lock:"+strings.Join(argStr, ","))
		if s.releaseErr != nil {
			return nil, s.releaseErr
		}
		return &peFakeLockRows{cols: []string{"released"}, vals: []driver.Value{int64(1)}}, nil
	default:
		return nil, fmt.Errorf("fake lock driver: unexpected query %q", q)
	}
}

type peFakeLockRows struct {
	cols []string
	vals []driver.Value
	idx  int
}

func (r *peFakeLockRows) Columns() []string { return r.cols }
func (r *peFakeLockRows) Close() error      { return nil }
func (r *peFakeLockRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.vals) {
		return io.EOF
	}
	dest[0] = r.vals[r.idx]
	r.idx++
	return nil
}

var peFakeLockDriverSeq int64

func peNewFakeMySQLDB(t *testing.T, state *peFakeLockState) (*gorm.DB, *sql.DB) {
	t.Helper()
	name := fmt.Sprintf("pe-fake-mysql-%d", atomic.AddInt64(&peFakeLockDriverSeq, 1))
	sql.Register(name, &peFakeLockDriver{state: state})
	sqlDB, err := sql.Open(name, "fake-dsn")
	if err != nil {
		t.Fatalf("sql.Open fake: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	db, err := gorm.Open(mysql.New(mysql.Config{
		DriverName:                name,
		Conn:                      sqlDB,
		SkipInitializeWithVersion: true,
	}), &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
	if err != nil {
		t.Fatalf("gorm.Open fake mysql: %v", err)
	}
	return db, sqlDB
}

// ==================== 测试 ====================

func TestPersonLock_IsMySQLDB(t *testing.T) {
	if IsMySQLDB(nil) {
		t.Fatal("nil db 应返回 false")
	}
	sqliteDB := newSvcTestDB(t, &model.Person{})
	if IsMySQLDB(sqliteDB) {
		t.Fatal("SQLite 应返回 false")
	}
	state := &peFakeLockState{}
	fakeDB, _ := peNewFakeMySQLDB(t, state)
	if !IsMySQLDB(fakeDB) {
		t.Fatal("MySQL dialector 应返回 true")
	}
}

func TestPersonLock_SQLiteSerializesAndPropagates(t *testing.T) {
	db := newSvcTestDB(t, &model.Person{})
	ctx := context.Background()

	// 空 userID 直接报错且不执行 fn
	called := false
	err := WithPersonUserLock(ctx, db, "", func() error {
		called = true
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "user id is empty") {
		t.Fatalf("空 userID 错误 = %v", err)
	}
	if called {
		t.Fatal("空 userID 不应执行 fn")
	}

	// fn 错误原样传播
	sentinel := errors.New("fn boom")
	if err := WithPersonUserLock(ctx, db, "pe-lock-err", func() error { return sentinel }); !errors.Is(err, sentinel) {
		t.Fatalf("fn 错误应原样返回，got %v", err)
	}

	// 同用户并发写串行化：任意时刻只有一个 fn 在跑
	const n = 12
	var inFlight, maxInFlight, total int32
	var wg sync.WaitGroup
	errCh := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := WithPersonUserLock(ctx, db, "pe-lock-serial", func() error {
				cur := atomic.AddInt32(&inFlight, 1)
				for {
					old := atomic.LoadInt32(&maxInFlight)
					if cur <= old || atomic.CompareAndSwapInt32(&maxInFlight, old, cur) {
						break
					}
				}
				time.Sleep(2 * time.Millisecond)
				atomic.AddInt32(&inFlight, -1)
				atomic.AddInt32(&total, 1)
				return nil
			})
			if err != nil {
				errCh <- err
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("并发锁错误: %v", err)
	}
	if maxInFlight != 1 {
		t.Fatalf("同用户并发应串行，maxInFlight=%d", maxInFlight)
	}
	if total != n {
		t.Fatalf("fn 执行次数 = %d, want %d", total, n)
	}

	// 不同用户互不阻塞：A 持锁期间 B 能完成
	entered := make(chan struct{})
	release := make(chan struct{})
	doneA := make(chan struct{})
	go func() {
		defer close(doneA)
		_ = WithPersonUserLock(ctx, db, "pe-lock-userA", func() error {
			close(entered)
			<-release
			return nil
		})
	}()
	<-entered
	doneB := make(chan error, 1)
	go func() {
		doneB <- WithPersonUserLock(ctx, db, "pe-lock-userB", func() error { return nil })
	}()
	select {
	case err := <-doneB:
		if err != nil {
			t.Fatalf("user B lock err: %v", err)
		}
	case <-time.After(2 * time.Second):
		close(release)
		<-doneA
		t.Fatal("不同用户不应互相阻塞")
	}
	close(release)
	<-doneA

	// fn panic 后锁仍释放（下一个同用户调用可继续）
	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Errorf("预期 panic 向上传播")
			}
		}()
		_ = WithPersonUserLock(ctx, db, "pe-lock-panic", func() error { panic("fn panic") })
	}()
	if err := WithPersonUserLock(ctx, db, "pe-lock-panic", func() error { return nil }); err != nil {
		t.Fatalf("panic 后锁未释放: %v", err)
	}

	// ctx 透传
	type ctxKey struct{}
	cctx := context.WithValue(ctx, ctxKey{}, "v")
	if err := WithPersonUserLock(cctx, db, "pe-lock-ctx", func() error {
		if cctx.Value(ctxKey{}) != "v" {
			t.Errorf("ctx 值丢失")
		}
		return nil
	}); err != nil {
		t.Fatalf("ctx 路径: %v", err)
	}
}

func TestPersonLock_MySQLPath(t *testing.T) {
	ctx := context.Background()

	t.Run("成功加锁解锁并固定同一连接", func(t *testing.T) {
		state := &peFakeLockState{}
		db, sqlDB := peNewFakeMySQLDB(t, state)
		sqlDB.SetMaxOpenConns(1)
		gotCtx := false
		err := WithPersonUserLock(ctx, db, "u1", func() error {
			state.record("fn")
			gotCtx = true
			return nil
		})
		if err != nil || !gotCtx {
			t.Fatalf("MySQL lock path = %v, fn=%v", err, gotCtx)
		}
		events := state.snapshotEvents()
		want := []string{"get_lock:person:u1,5", "fn", "release_lock:person:u1"}
		if strings.Join(events, "|") != strings.Join(want, "|") {
			t.Fatalf("SQL 事件顺序 = %v, want %v", events, want)
		}
		state.mu.Lock()
		getCalls, relCalls := state.getLockCalls, state.releaseCalls
		state.mu.Unlock()
		if getCalls != 1 || relCalls != 1 {
			t.Fatalf("GET/RELEASE 次数 = %d/%d", getCalls, relCalls)
		}
		// 释放后连接回到池里可再次取锁
		if err := WithPersonUserLock(ctx, db, "u1", func() error { return nil }); err != nil {
			t.Fatalf("再次取锁失败（连接残留锁）: %v", err)
		}
	})

	t.Run("fn 错误在释放锁后原样返回", func(t *testing.T) {
		state := &peFakeLockState{}
		db, _ := peNewFakeMySQLDB(t, state)
		sentinel := errors.New("mysql fn boom")
		err := WithPersonUserLock(ctx, db, "u2", func() error { return sentinel })
		if !errors.Is(err, sentinel) {
			t.Fatalf("fn 错误应原样返回，got %v", err)
		}
		if state.releaseCalls != 1 {
			t.Fatalf("fn 返回错误后仍应 RELEASE_LOCK，calls=%d", state.releaseCalls)
		}
	})

	t.Run("GET_LOCK 返回 0 视为 busy", func(t *testing.T) {
		state := &peFakeLockState{getLockVals: []driver.Value{int64(0)}}
		db, _ := peNewFakeMySQLDB(t, state)
		fnCalled := false
		err := WithPersonUserLock(ctx, db, "u3", func() error { fnCalled = true; return nil })
		if !errors.Is(err, ErrPersonLockBusy) {
			t.Fatalf("拿不到锁应返回 ErrPersonLockBusy，got %v", err)
		}
		if fnCalled {
			t.Fatal("busy 时不应执行 fn")
		}
		if state.releaseCalls != 0 {
			t.Fatalf("未拿到锁不应 release，calls=%d", state.releaseCalls)
		}
	})

	t.Run("GET_LOCK 返回 NULL 视为 busy", func(t *testing.T) {
		state := &peFakeLockState{getLockVals: []driver.Value{nil}}
		db, _ := peNewFakeMySQLDB(t, state)
		err := WithPersonUserLock(ctx, db, "u3b", func() error { return nil })
		if !errors.Is(err, ErrPersonLockBusy) {
			t.Fatalf("NULL 结果应返回 ErrPersonLockBusy，got %v", err)
		}
	})

	t.Run("GET_LOCK 查询失败包装错误", func(t *testing.T) {
		state := &peFakeLockState{getLockErr: errors.New("lock db down")}
		db, _ := peNewFakeMySQLDB(t, state)
		err := WithPersonUserLock(ctx, db, "u4", func() error { return nil })
		if err == nil || !strings.Contains(err.Error(), "person lock: GET_LOCK") || !strings.Contains(err.Error(), "lock db down") {
			t.Fatalf("GET_LOCK 错误包装不符: %v", err)
		}
	})

	t.Run("RELEASE_LOCK 失败只 Warn 不影响 fn 结果", func(t *testing.T) {
		buf := logtest.Capture(t)
		state := &peFakeLockState{releaseErr: errors.New("release down")}
		db, _ := peNewFakeMySQLDB(t, state)
		called := false
		err := WithPersonUserLock(ctx, db, "u5", func() error { called = true; return nil })
		if err != nil || !called {
			t.Fatalf("RELEASE 失败不应改变 fn 结果: err=%v called=%v", err, called)
		}
		if state.releaseCalls != 1 {
			t.Fatalf("RELEASE 调用次数 = %d", state.releaseCalls)
		}
		if !strings.Contains(buf.String(), "RELEASE_LOCK failed") {
			t.Fatalf("应记录 RELEASE_LOCK Warn，日志: %s", buf.String())
		}
	})

	t.Run("db.DB 获取失败", func(t *testing.T) {
		// 只带 dialector、ConnPool 为 nil 的 gorm.DB：DB() 返回 ErrInvalidDB
		broken := &gorm.DB{Config: &gorm.Config{Dialector: mysql.New(mysql.Config{DriverName: "stub"})}}
		err := WithPersonUserLock(ctx, broken, "u7", func() error { return nil })
		if err == nil || !strings.Contains(err.Error(), "person lock: get sql db") {
			t.Fatalf("db.DB 失败应包装错误，got %v", err)
		}
	})

	t.Run("acquire conn 失败", func(t *testing.T) {
		state := &peFakeLockState{}
		db, sqlDB := peNewFakeMySQLDB(t, state)
		if err := sqlDB.Close(); err != nil {
			t.Fatalf("close sqlDB: %v", err)
		}
		err := WithPersonUserLock(ctx, db, "u8", func() error { return nil })
		if err == nil || !strings.Contains(err.Error(), "person lock: acquire conn") {
			t.Fatalf("acquire conn 失败应包装错误，got %v", err)
		}
	})
}
