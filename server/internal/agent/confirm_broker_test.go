package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/tool"
)

func TestToolConfirmBroker_ResolveRules(t *testing.T) {
	b := NewToolConfirmBroker()
	ch := b.Register("cid", "u1", "c1", "t1")
	if b.PendingCount() != 1 {
		t.Fatalf("pending count=%d", b.PendingCount())
	}
	// 错误 user / 错误 conv / 错误 turn / 不存在 都统一 not found，不消费
	if err := b.Resolve("cid", "u2", "", "", true); !errors.Is(err, ErrToolConfirmNotFound) {
		t.Errorf("wrong user err=%v", err)
	}
	if err := b.Resolve("cid", "u1", "c2", "", true); !errors.Is(err, ErrToolConfirmNotFound) {
		t.Errorf("wrong conv err=%v", err)
	}
	if err := b.Resolve("cid", "u1", "", "t2", true); !errors.Is(err, ErrToolConfirmNotFound) {
		t.Errorf("wrong turn err=%v", err)
	}
	if err := b.Resolve("nope", "u1", "", "", true); !errors.Is(err, ErrToolConfirmNotFound) {
		t.Errorf("missing err=%v", err)
	}
	if b.PendingCount() != 1 {
		t.Errorf("rejected resolves must not consume pending")
	}
	// 正确回执只生效一次
	if err := b.Resolve("cid", "u1", "c1", "t1", true); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	select {
	case v := <-ch:
		if !v {
			t.Error("expected approved=true")
		}
	case <-time.After(time.Second):
		t.Fatal("not woken")
	}
	if b.PendingCount() != 0 {
		t.Errorf("pending should be cleaned")
	}
	if err := b.Resolve("cid", "u1", "c1", "t1", false); !errors.Is(err, ErrToolConfirmNotFound) {
		t.Errorf("second resolve should be not found: %v", err)
	}
	// Unregister 幂等
	_ = b.Register("x", "u1", "c1", "t1")
	b.Unregister("x")
	b.Unregister("x")
	if b.PendingCount() != 0 {
		t.Errorf("unregister failed")
	}
}

func TestMakeConfirmFunc_EventsAndUnsupported(t *testing.T) {
	broker := NewToolConfirmBroker()
	o := New(&OrchestratorConfig{WorkerRoleRepo: noopWorkerRoleStore{}, ConfirmBroker: broker, ConfirmTimeoutSeconds: 1})
	// SupportsToolConfirm=false → 不创建 Confirm 回调（工具将立即 denied）
	req := &RunRequest{UserID: "u1", ConversationID: "c1", SupportsToolConfirm: false}
	if fn := o.makeConfirmFunc(context.Background(), req, "t1", make(chan *llm.StreamEvent, 1)); fn != nil {
		t.Fatal("ConfirmSupported=false must not create Confirm callback")
	}
	// SupportsToolConfirm=true + 事件发送 + 用户同意
	req.SupportsToolConfirm = true
	events := make(chan *llm.StreamEvent, 1)
	fn := o.makeConfirmFunc(context.Background(), req, "turn-1", events)
	if fn == nil {
		t.Fatal("expected Confirm callback")
	}
	go func() {
		evt := <-events
		if evt.Type != "tool_confirm" {
			t.Errorf("event type=%s", evt.Type)
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(evt.Content), &payload); err != nil {
			t.Errorf("payload json: %v", err)
		}
		if payload["tool"] != "proactive" || payload["function"] != "create_task" || payload["title"] != "创建任务" {
			t.Errorf("payload fields wrong: %+v", payload)
		}
		if payload["confirm_id"] == "" || payload["deadline_at"] == "" {
			t.Errorf("payload missing confirm_id/deadline_at: %+v", payload)
		}
		sections, _ := payload["sections"].([]any)
		if len(sections) != 1 {
			t.Errorf("sections=%v", payload["sections"])
		}
		cid, _ := payload["confirm_id"].(string)
		// 错误 turn 不能唤醒
		if err := broker.Resolve(cid, "u1", "c1", "wrong-turn", true); !errors.Is(err, ErrToolConfirmNotFound) {
			t.Errorf("wrong turn resolve err=%v", err)
		}
		if err := broker.Resolve(cid, "u1", "c1", "turn-1", true); err != nil {
			t.Errorf("resolve err=%v", err)
		}
	}()
	dec := fn(&tool.ConfirmRequest{Tool: "proactive", Function: "create_task", Title: "创建任务", Sections: []tool.ConfirmSection{{Heading: "何时运行", Lines: []string{"每天 09:00"}}}})
	if dec == nil || !dec.Approved {
		t.Fatalf("decision=%+v want approved", dec)
	}
	// 用户拒绝
	events = make(chan *llm.StreamEvent, 1)
	fn = o.makeConfirmFunc(context.Background(), req, "turn-2", events)
	go func() {
		evt := <-events
		var payload map[string]any
		_ = json.Unmarshal([]byte(evt.Content), &payload)
		_ = broker.Resolve(payload["confirm_id"].(string), "u1", "c1", "turn-2", false)
	}()
	dec = fn(&tool.ConfirmRequest{Tool: "proactive", Function: "delete_task", Title: "删除"})
	if dec == nil || dec.Approved || dec.TimedOut || !strings.Contains(dec.Message, "拒绝") {
		t.Errorf("reject decision=%+v", dec)
	}
	// 超时 → TimedOut=true；pending 清理
	o.confirmTimeout = 30 * time.Millisecond
	events = make(chan *llm.StreamEvent, 1)
	fn = o.makeConfirmFunc(context.Background(), req, "turn-3", events)
	dec = fn(&tool.ConfirmRequest{Tool: "proactive", Function: "update_task", Title: "更新"})
	if dec == nil || dec.Approved || !dec.TimedOut {
		t.Errorf("timeout decision=%+v", dec)
	}
	if broker.PendingCount() != 0 {
		t.Errorf("pending leak after timeout: %d", broker.PendingCount())
	}
	// 事件通道满且 turn 取消 → denied（不阻塞 120s；不立刻 default 丢弃）
	events = make(chan *llm.StreamEvent, 1)
	events <- &llm.StreamEvent{Type: "occupied"}
	sctx, scancel := context.WithCancel(context.Background())
	fn = o.makeConfirmFunc(sctx, req, "turn-4", events)
	sdone := make(chan *tool.ConfirmDecision, 1)
	go func() {
		sdone <- fn(&tool.ConfirmRequest{Tool: "proactive", Function: "create_task", Title: "x"})
	}()
	time.Sleep(20 * time.Millisecond)
	scancel()
	select {
	case dec = <-sdone:
		if dec == nil || dec.Approved || dec.TimedOut {
			t.Errorf("send cancel should deny: %+v", dec)
		}
	case <-time.After(time.Second):
		t.Fatal("send full channel did not return on ctx cancel")
	}
	if broker.PendingCount() != 0 {
		t.Errorf("pending leak after send cancel: %d", broker.PendingCount())
	}
	fnNil := o.makeConfirmFunc(context.Background(), req, "turn-5", nil)
	if dec := fnNil(&tool.ConfirmRequest{}); dec == nil || dec.Approved {
		t.Errorf("nil events should deny: %+v", dec)
	}
	// turn 取消（ctx cancel）→ 立即 denied 并清理 pending
	o.confirmTimeout = 10 * time.Second
	cctx, cancel := context.WithCancel(context.Background())
	events = make(chan *llm.StreamEvent, 1)
	fn = o.makeConfirmFunc(cctx, req, "turn-6", events)
	done := make(chan *tool.ConfirmDecision, 1)
	go func() {
		done <- fn(&tool.ConfirmRequest{Tool: "proactive", Function: "create_task", Title: "取消"})
	}()
	<-events
	// 取消后不能阻塞等待 10s；同时卡在 broker 等待里
	cancel()
	select {
	case dec := <-done:
		if dec == nil || dec.Approved || dec.TimedOut {
			t.Errorf("cancel should deny immediately: %+v", dec)
		}
	case <-time.After(time.Second):
		t.Fatal("confirm did not return on ctx cancel")
	}
	if broker.PendingCount() != 0 {
		t.Errorf("pending leak after ctx cancel: %d", broker.PendingCount())
	}
}
