package agent

import (
	"context"
	"errors"
	"testing"
	"time"
)

// fakeActivity 记录调用次数，用来验证 cron 接线。
type fakeActivity struct {
	recompute   int
	cleanup     int
	cleanupDays int
	due         bool
	dueErr      error
	dueCalls    int
}

func (f *fakeActivity) Recompute() error { f.recompute++; return nil }
func (f *fakeActivity) RecomputeDue(maxAge time.Duration) (bool, error) {
	f.dueCalls++
	return f.due, f.dueErr
}
func (f *fakeActivity) CleanupExpired(days int) (int64, error) {
	f.cleanup++
	f.cleanupDays = days
	return 0, nil
}

// TestRecomputeActivity_RecomputesAndCleans 回归：每个墙钟节拍都无条件全量重算 + 清理。
func TestRecomputeActivity_RecomputesAndCleans(t *testing.T) {
	f := &fakeActivity{}
	cr := &CronRunner{activity: f}
	cr.recomputeActivity(context.Background())

	if f.recompute != 1 {
		t.Errorf("recompute = %d, want 1（每节拍都要重算）", f.recompute)
	}
	if f.cleanup != 1 {
		t.Fatalf("cleanup = %d, want 1", f.cleanup)
	}
	if f.cleanupDays != 90 {
		t.Errorf("cleanupDays = %d, want 90", f.cleanupDays)
	}
}

// TestRecomputeActivity_Disabled 未启用（nil）时两者都不跑，不 panic。
func TestRecomputeActivity_Disabled(t *testing.T) {
	cr := &CronRunner{}
	cr.recomputeActivity(context.Background())
}

// TestActivityStartCheck_Fresh 派生数据新鲜时只清理，不重建。
func TestActivityStartCheck_Fresh(t *testing.T) {
	f := &fakeActivity{due: false}
	cr := &CronRunner{activity: f}
	cr.checkActivityOnStart()

	if f.dueCalls != 1 {
		t.Errorf("RecomputeDue 调用 %d 次，want 1", f.dueCalls)
	}
	if f.recompute != 0 {
		t.Errorf("启动不该重建，实际 %d 次", f.recompute)
	}
	if f.cleanup != 1 {
		t.Errorf("启动必须清理 1 次，实际 %d", f.cleanup)
	}
}

// TestActivityStartCheck_StaleDoesNotRecompute 过期时也不在启动时重建：
// 重建只走墙钟夜间窗口（回归：频繁重启把重建反复打断、IO 打满）。
func TestActivityStartCheck_StaleDoesNotRecompute(t *testing.T) {
	f := &fakeActivity{due: true}
	cr := &CronRunner{activity: f}
	cr.checkActivityOnStart()

	if f.recompute != 0 {
		t.Errorf("启动不该重建（等墙钟窗口），实际 %d 次", f.recompute)
	}
	if f.cleanup != 1 {
		t.Errorf("过期时启动仍需清理 1 次，实际 %d", f.cleanup)
	}
}

// TestActivityStartCheck_ErrorsSkip 判不出过期与否时不重建，但清理照跑。
func TestActivityStartCheck_ErrorsSkip(t *testing.T) {
	f := &fakeActivity{dueErr: errors.New("db broken")}
	cr := &CronRunner{activity: f}
	cr.checkActivityOnStart()

	if f.recompute != 0 {
		t.Errorf("RecomputeDue 出错时不该重建，实际 %d 次", f.recompute)
	}
	if f.cleanup != 1 {
		t.Errorf("状态读不到也要清理，实际 %d 次", f.cleanup)
	}
}
