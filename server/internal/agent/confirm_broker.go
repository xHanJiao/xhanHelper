package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/tool"
)

// ErrToolConfirmNotFound — confirm_id 不存在/已消费/用户或轮次不匹配（controller 统一 404，避免探测）。
var ErrToolConfirmNotFound = errors.New("tool confirm not found")

type pendingToolConfirm struct {
	userID string
	convID string
	turnID string
	ch     chan bool
}

// ToolConfirmBroker — 服务端工具调用前确认的 pending 路由（只存按 confirm_id 的等待方）。
// 重放/续传复用 TurnStream 帧缓冲，不在这里另存 payload。
type ToolConfirmBroker struct {
	mu      sync.Mutex
	pending map[string]*pendingToolConfirm
}

func NewToolConfirmBroker() *ToolConfirmBroker {
	return &ToolConfirmBroker{pending: make(map[string]*pendingToolConfirm)}
}

// Register 登记一次确认等待；必须在发出 tool_confirm 帧之前调用。
func (b *ToolConfirmBroker) Register(confirmID, userID, convID, turnID string) <-chan bool {
	ch := make(chan bool, 1)
	b.mu.Lock()
	b.pending[confirmID] = &pendingToolConfirm{userID: userID, convID: convID, turnID: turnID, ch: ch}
	b.mu.Unlock()
	return ch
}

// Unregister 清理登记（幂等）。
func (b *ToolConfirmBroker) Unregister(confirmID string) {
	b.mu.Lock()
	delete(b.pending, confirmID)
	b.mu.Unlock()
}

// Resolve 回执路由：校验用户归属（以及提供的 turn/conversation），只第一次生效。
func (b *ToolConfirmBroker) Resolve(confirmID, userID, convID, turnID string, approved bool) error {
	b.mu.Lock()
	pc, ok := b.pending[confirmID]
	if !ok || pc == nil || pc.userID != userID {
		b.mu.Unlock()
		return ErrToolConfirmNotFound
	}
	if convID != "" && pc.convID != "" && pc.convID != convID {
		ok = false
	}
	if turnID != "" && pc.turnID != "" && pc.turnID != turnID {
		ok = false
	}
	if ok {
		delete(b.pending, confirmID)
	}
	b.mu.Unlock()
	if !ok {
		return ErrToolConfirmNotFound
	}
	pc.ch <- approved
	return nil
}

// PendingCount 当前等待中的确认数（测试/排障用）。
func (b *ToolConfirmBroker) PendingCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.pending)
}

// makeConfirmFunc 构造主循环工具的执行期确认回调；不支持确认的客户端返回 nil。
func (o *Orchestrator) ResolveToolConfirm(confirmID, userID, convID, turnID string, approved bool) error {
	if o.confirmBroker == nil {
		return ErrToolConfirmNotFound
	}
	return o.confirmBroker.Resolve(confirmID, userID, convID, turnID, approved)
}

func (o *Orchestrator) makeConfirmFunc(ctx context.Context, req *RunRequest, turnID string, events chan<- *llm.StreamEvent) tool.ConfirmFunc {
	if req == nil || !req.SupportsToolConfirm || o.confirmBroker == nil {
		return nil
	}
	return func(cr *tool.ConfirmRequest) *tool.ConfirmDecision {
		if cr == nil {
			return &tool.ConfirmDecision{Approved: false, Message: "确认请求为空"}
		}
		if events == nil {
			return &tool.ConfirmDecision{Approved: false, Message: "当前上下文不支持任务确认条"}
		}
		confirmID := uuid.NewString()
		timeout := o.confirmTimeout
		if timeout <= 0 {
			timeout = 120 * time.Second
		}
		deadline := time.Now().Add(timeout)
		ch := o.confirmBroker.Register(confirmID, req.UserID, req.ConversationID, turnID)
		defer o.confirmBroker.Unregister(confirmID)
		payload, err := json.Marshal(map[string]any{
			"confirm_id":  confirmID,
			"tool":        cr.Tool,
			"function":    cr.Function,
			"title":       cr.Title,
			"sections":    cr.Sections,
			"deadline_at": deadline.UTC().Format(time.RFC3339),
		})
		if err != nil {
			return &tool.ConfirmDecision{Approved: false, Message: "确认请求序列化失败"}
		}
		evt := &llm.StreamEvent{Type: "tool_confirm", Content: string(payload)}
		var ctxDone <-chan struct{}
		if ctx != nil {
			ctxDone = ctx.Done()
		}
		// 发送阻塞上限 5s；SSE 通道关闭/满或 turn 取消时 denied。
		sendTimer := time.NewTimer(5 * time.Second)
		select {
		case events <- evt:
			sendTimer.Stop()
		case <-sendTimer.C:
			return &tool.ConfirmDecision{Approved: false, Message: "确认请求发送超时"}
		case <-ctxDone:
			sendTimer.Stop()
			return &tool.ConfirmDecision{Approved: false, Message: "请求已取消"}
		}
		timer := time.NewTimer(time.Until(deadline))
		defer timer.Stop()
		select {
		case approved := <-ch:
			if approved {
				return &tool.ConfirmDecision{Approved: true}
			}
			return &tool.ConfirmDecision{Approved: false, Message: "用户拒绝"}
		case <-timer.C:
			return &tool.ConfirmDecision{Approved: false, TimedOut: true, Message: "确认超时"}
		case <-ctxDone:
			return &tool.ConfirmDecision{Approved: false, Message: "请求已取消"}
		}
	}
}

// ConfirmPayload 解析客户端 tool_confirm 事件 payload（测试/诊断用）。
type ConfirmPayload struct {
	ConfirmID string `json:"confirm_id"`
	Tool      string `json:"tool"`
	Function  string `json:"function"`
	Title     string `json:"title"`
	Sections  []struct {
		Heading string   `json:"heading"`
		Lines   []string `json:"lines"`
	} `json:"sections"`
	DeadlineAt string `json:"deadline_at"`
}

// ParseConfirmPayload 解析 tool_confirm 事件 JSON（校验空行归一化）。
func ParseConfirmPayload(raw string) (*ConfirmPayload, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, errors.New("empty confirm payload")
	}
	var p ConfirmPayload
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return nil, err
	}
	return &p, nil
}
