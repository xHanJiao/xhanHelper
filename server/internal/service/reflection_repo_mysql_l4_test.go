package service

import (
	"context"
	"sync"
	"testing"
	"time"

	"xhan-helper/internal/model"
	"xhan-helper/internal/testutil"
)

func TestReflectionMySQL_ConcurrentEnableEligibleAndDisableFinalize(t *testing.T) {
	db := testutil.OpenL4MySQL(t)
	if err := db.AutoMigrate(&model.ProactiveTask{}, &model.ProactiveRun{}, &model.ProactiveDelivery{}, &model.Conversation{}, &model.Message{}); err != nil {
		t.Fatalf("mysql migrate: %v", err)
	}
	repo := NewProactiveRepo(db)
	ctx := context.Background()
	uid := "l4-ref-" + time.Now().Format("150405.000000") + "-u1"
	t.Cleanup(func() {
		db.Exec("DELETE FROM proactive_deliveries WHERE user_id LIKE ?", uid+"%")
		db.Exec("DELETE FROM proactive_runs WHERE user_id LIKE ?", uid+"%")
		db.Exec("DELETE FROM proactive_tasks WHERE user_id LIKE ?", uid+"%")
	})
	now := time.Now().UTC().Truncate(time.Second)
	// 并发首次 enable：唯一索引冲突被吸收
	var wg sync.WaitGroup
	start := make(chan struct{})
	ids := make([]string, 4)
	errs := make([]error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			task, err := repo.SetReflectionEnabled(ctx, uid, true, now, "Asia/Shanghai", ReflectionInstruction, `{"version":1}`)
			errs[i] = err
			if task != nil {
				ids[i] = task.ID
			}
		}(i)
	}
	close(start)
	wg.Wait()
	for i := 0; i < 4; i++ {
		if errs[i] != nil || ids[i] == "" {
			t.Fatalf("mysql concurrent enable[%d]: id=%q err=%v", i, ids[i], errs[i])
		}
		if ids[i] != ids[0] {
			t.Errorf("mysql concurrent enable different task ids: %v", ids)
		}
	}
	// 并发 eligible：只成功一条
	cfg := reflectionCfg()
	cfg.MinIntervalMinutes = 0
	wg = sync.WaitGroup{}
	start = make(chan struct{})
	reasons := make([]string, 3)
	runErrs := make([]error, 3)
	runs := make([]*model.ProactiveRun, 3)
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			runs[i], _, reasons[i], runErrs[i] = repo.CreateReflectionRunIfEligible(ctx, uid, now, cfg)
		}(i)
	}
	close(start)
	wg.Wait()
	accepted := 0
	var runID string
	for i := range reasons {
		if reasons[i] == "accepted" {
			accepted++
			if runs[i] != nil {
				runID = runs[i].ID
			}
		}
	}
	if accepted != 1 {
		t.Fatalf("mysql concurrent eligible accepted=%d reasons=%v errs=%v", accepted, reasons, runErrs)
	}
	// 将其推进到 running，然后并发 finalize(need_user) + 禁用：最终 silent 无 pending delivery
	if err := db.Model(&model.ProactiveRun{}).Where("id = ?", runID).Updates(map[string]any{
		"state": model.ProactiveRunRunning, "attempt_count": 1, "started_at": now,
	}).Error; err != nil {
		t.Fatal(err)
	}
	refKey := FollowUpRefKey("e-mysql")
	wg = sync.WaitGroup{}
	start = make(chan struct{})
	var finErr, disErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		finErr = repo.FinalizeRun(ctx, runID, now, FinalizeOpts{
			State: model.ProactiveRunNeedUser, Summary: "s", DeliveryKind: model.ProactiveDeliveryQuestion,
			DeliveryTitle: "问", DeliveryBody: "s\n\nq", DeliveryQuestion: "q", DeliveryTTL: time.Hour,
			RefKey: &refKey, ReflectionGate: &ReflectionFinalizeGate{MaxDeliveriesPerDay: 2, Now: now},
		})
	}()
	go func() {
		defer wg.Done()
		<-start
		_, disErr = repo.SetReflectionEnabled(ctx, uid, false, now, "Asia/Shanghai", ReflectionInstruction, `{"version":1}`)
	}()
	close(start)
	wg.Wait()
	if finErr != nil || disErr != nil {
		t.Fatalf("mysql disable/finalize concurrent errors: fin=%v dis=%v", finErr, disErr)
	}
	var pending int64
	db.Model(&model.ProactiveDelivery{}).Where("user_id = ? AND state = ?", uid, model.ProactiveDeliveryPending).Count(&pending)
	if pending != 0 {
		t.Errorf("mysql disable/finalize left %d pending deliveries", pending)
	}
	var run model.ProactiveRun
	if err := db.Where("id = ?", runID).First(&run).Error; err != nil {
		t.Fatal(err)
	}
	if run.State != model.ProactiveRunSilent && run.State != model.ProactiveRunCancelled {
		// running run 不被打断，只应按 silent 收尾
		t.Errorf("mysql concurrent finalize state=%s want silent", run.State)
	}
}
