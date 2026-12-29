package controller

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"xhan-helper/internal/logging/logtest"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

type personDebugEnv struct {
	db         *gorm.DB
	msgRepo    *service.MessageRepo
	memRepo    *service.UserMemoryRepo
	noteRepo   *service.NoteRepo
	costRepo   *service.LlmCostRepo
	priceRepo  *service.LlmPriceRepo
	personRepo *service.PersonRepo
	h          *MessageDebugHandler
}

func setupPersonDebugEnv(t *testing.T) *personDebugEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.Message{}, &model.UserMemory{}, &model.Note{}, &model.LlmCostDetail{}, &model.LlmModelPrice{}, &model.Person{})
	msgRepo := service.NewMessageRepo(db, service.NewConversationRuntime())
	memRepo := service.NewUserMemoryRepo(db)
	noteRepo := service.NewNoteRepo(db)
	costRepo := service.NewLlmCostRepo(db)
	priceRepo := service.NewLlmPriceRepo(db)
	personRepo := service.NewPersonRepo(db)
	h := NewMessageDebugHandler(msgRepo, memRepo, noteRepo, costRepo, priceRepo, personRepo)
	return &personDebugEnv{
		db: db, msgRepo: msgRepo, memRepo: memRepo, noteRepo: noteRepo,
		costRepo: costRepo, priceRepo: priceRepo, personRepo: personRepo, h: h,
	}
}

func seedDebugMessage(t *testing.T, env *personDebugEnv, m model.Message) {
	t.Helper()
	if m.Status == 0 {
		m.Status = model.MsgStatusNormal
	}
	if m.Role == "" {
		m.Role = "user"
	}
	if m.ConversationID == "" {
		m.ConversationID = "c1"
	}
	if err := env.db.Create(&m).Error; err != nil {
		t.Fatalf("seed message %s: %v", m.ID, err)
	}
}

func seedDebugPerson(t *testing.T, env *personDebugEnv, p model.Person) {
	t.Helper()
	if p.Aliases == "" {
		p.Aliases = "[]"
	}
	if p.Status == "" {
		p.Status = model.PersonStatusActive
	}
	if p.Name == "" {
		p.Name = "测试人物"
	}
	if err := env.db.Create(&p).Error; err != nil {
		t.Fatalf("seed person %s: %v", p.ID, err)
	}
}

type personLookupResp struct {
	Status string `json:"status"`
	Data   struct {
		Type    string `json:"type"`
		ID      string `json:"id"`
		Content string `json:"content"`
	} `json:"data"`
}

type personErrorResp struct {
	Status    string `json:"status"`
	ErrorCode int    `json:"errorCode"`
	ErrMsg    string `json:"errMsg"`
}

func decodePersonLookup(t *testing.T, body []byte) personLookupResp {
	t.Helper()
	var out personLookupResp
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode lookup response: %v (%s)", err, body)
	}
	return out
}

func decodePersonError(t *testing.T, body []byte) personErrorResp {
	t.Helper()
	var out personErrorResp
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode error response: %v (%s)", err, body)
	}
	return out
}

func decodeBatchResults(t *testing.T, body []byte) []map[string]any {
	t.Helper()
	var out struct {
		Status string `json:"status"`
		Data   struct {
			Results []map[string]any `json:"results"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode batch response: %v (%s)", err, body)
	}
	if out.Status != "ok" {
		t.Fatalf("batch status = %q body=%s", out.Status, body)
	}
	return out.Data.Results
}

func TestPersonDebugSummary(t *testing.T) {
	cases := []struct {
		name string
		p    model.Person
		want string
	}{
		{
			name: "全字段",
			p:    model.Person{Name: "常勇", Aliases: `["小勇","阿勇"]`, Circle: "家人", Relation: "弟弟", IsCore: true, Summary: "摘要正文"},
			want: "常勇（别名: 小勇 / 阿勇） [家人] 弟弟 · 核心关系\n摘要正文",
		},
		{
			name: "仅主名且空白摘要省略",
			p:    model.Person{Name: "常勇", Aliases: `[]`, Summary: "   "},
			want: "常勇",
		},
		{
			name: "损坏别名忽略",
			p:    model.Person{Name: "常勇", Aliases: `{bad`, Summary: ""},
			want: "常勇",
		},
		{
			name: "单别名无关系",
			p:    model.Person{Name: "常静", Aliases: `["小静"]`},
			want: "常静（别名: 小静）",
		},
		{
			name: "只有分组",
			p:    model.Person{Name: "常静", Aliases: `[]`, Circle: "朋友"},
			want: "常静 [朋友]",
		},
		{
			name: "只有关系",
			p:    model.Person{Name: "常静", Aliases: `[]`, Relation: "同事"},
			want: "常静 同事",
		},
		{
			name: "只有核心标记",
			p:    model.Person{Name: "常静", Aliases: `[]`, IsCore: true},
			want: "常静 · 核心关系",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := personDebugSummary(&tc.p); got != tc.want {
				t.Fatalf("summary = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMessageDebugHandler_PersonLookupByIDAndCandidate(t *testing.T) {
	env := setupPersonDebugEnv(t)
	seedDebugMessage(t, env, model.Message{ID: "msg1", UserID: "u1", ConversationID: "c1", Content: "问"})
	seedDebugMessage(t, env, model.Message{ID: "msgU2", UserID: "u2", ConversationID: "c2", Content: "别人"})
	seedDebugPerson(t, env, model.Person{
		ID: "p1", UserID: "u1", Name: "常勇", Aliases: `["小勇","阿勇"]`,
		Circle: "家人", Relation: "弟弟", IsCore: true, Summary: "摘要正文",
	})
	seedDebugPerson(t, env, model.Person{
		ID: "p2", UserID: "u1", Name: "常静", Aliases: `["小勇"]`,
		Circle: "朋友", Relation: "同学", Summary: "候选摘要",
	})
	seedDebugPerson(t, env, model.Person{
		ID: "p3", UserID: "u1", Name: "已合并", Aliases: `["小勇"]`,
		Status: model.PersonStatusMerged, Summary: "合并旧卡",
	})
	seedDebugPerson(t, env, model.Person{
		ID: "p4", UserID: "u1", Name: "忘掉的人", Aliases: `["小勇"]`,
		Status: model.PersonStatusForgotten, Summary: "忘掉旧卡",
	})
	seedDebugPerson(t, env, model.Person{
		ID: "p5", UserID: "u2", Name: "别人", Aliases: `["小勇"]`, Summary: "别人的卡",
	})
	seedDebugPerson(t, env, model.Person{
		ID: "p6", UserID: "u1", Name: "CJ", Aliases: `[]`, Summary: "大写英文名",
	})

	lookup := func(query string) personLookupResp {
		t.Helper()
		c, w := newCtrlContext(http.MethodGet, "/api/admin/resource-lookup?"+query, "", nil)
		env.h.LookupResource(c)
		if w.Code != http.StatusOK {
			t.Fatalf("query=%s status=%d body=%s", query, w.Code, w.Body.String())
		}
		return decodePersonLookup(t, w.Body.Bytes())
	}

	const p1Summary = "常勇（别名: 小勇 / 阿勇） [家人] 弟弟 · 核心关系\n摘要正文"

	// 按 person id 直接命中。
	out := lookup("type=person&id=p1&message_id=msg1")
	if out.Status != "ok" || out.Data.Type != "person" || out.Data.ID != "p1" || out.Data.Content != p1Summary {
		t.Fatalf("by id = %+v", out)
	}

	// p: 前缀 + 前后空白。
	out = lookup("type=person&id=p%3Ap1&message_id=msg1")
	if out.Data.ID != "p:p1" || out.Data.Content != p1Summary {
		t.Fatalf("by p: prefix = %+v", out)
	}
	out = lookup("type=person&id=%20p%3Ap1%20&message_id=%20msg1%20")
	if out.Data.Content != p1Summary {
		t.Fatalf("trimmed prefix/msg id = %+v", out)
	}

	// 未按 id 命中时按规范化主名/别名返候选（只认当前用户 active；p3 merged/p4 forgotten/p5 他人均不出现）。
	out = lookup("type=person&id=小勇&message_id=msg1")
	wantCandidates := "候选:\n" + p1Summary + "\n---\n常静（别名: 小勇） [朋友] 同学\n候选摘要"
	if out.Data.Content != wantCandidates {
		t.Fatalf("candidates = %q, want %q", out.Data.Content, wantCandidates)
	}

	// 规范化匹配：小写 cj 命中主名 CJ。
	out = lookup("type=person&id=cj&message_id=msg1")
	if out.Data.Content != "候选:\nCJ\n大写英文名" {
		t.Fatalf("normalized name lookup = %+v", out)
	}

	// 状态/越权/空 id 一律按不存在返回 404。
	for _, tc := range []struct {
		name  string
		query string
	}{
		{"merged id", "type=person&id=p3&message_id=msg1"},
		{"forgotten id", "type=person&id=p4&message_id=msg1"},
		{"merged name", "type=person&id=已合并&message_id=msg1"},
		{"forgotten name", "type=person&id=忘掉的人&message_id=msg1"},
		{"other user card", "type=person&id=p5&message_id=msg1"},
		{"nonexistent", "type=person&id=nope&message_id=msg1"},
		{"empty id", "type=person&id=&message_id=msg1"},
		{"prefix only", "type=person&id=p%3A&message_id=msg1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, w := newCtrlContext(http.MethodGet, "/api/admin/resource-lookup?"+tc.query, "", nil)
			env.h.LookupResource(c)
			if w.Code != http.StatusNotFound {
				t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
			}
			errResp := decodePersonError(t, w.Body.Bytes())
			if errResp.Status != "error" || errResp.ErrorCode != 404 || errResp.ErrMsg != "人物不存在" {
				t.Errorf("error body = %+v", errResp)
			}
		})
	}

	// person 请求缺 message_id / 仅空白 → 400。
	for _, query := range []string{"type=person&id=p1", "type=person&id=p1&message_id=%20%20"} {
		c, w := newCtrlContext(http.MethodGet, "/api/admin/resource-lookup?"+query, "", nil)
		env.h.LookupResource(c)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("query=%s status=%d body=%s", query, w.Code, w.Body.String())
		}
		errResp := decodePersonError(t, w.Body.Bytes())
		if errResp.ErrorCode != 400 || errResp.ErrMsg != "person 查询必须带 message_id" {
			t.Errorf("error body = %+v", errResp)
		}
	}

	// message_id 不存在、属于他人、子会话、已删消息 → 404 消息不存在。
	seedDebugMessage(t, env, model.Message{ID: "msgSub", UserID: "u1", ConversationID: "c1", IsSubAgent: true, Content: "子"})
	seedDebugMessage(t, env, model.Message{ID: "msgDel", UserID: "u1", ConversationID: "c1", Status: 2, Content: "删"})
	for _, tc := range []struct {
		name  string
		msgID string
	}{
		{"missing message", "nope"},
		{"other user message", "msgU2"},
		{"sub agent message", "msgSub"},
		{"deleted message", "msgDel"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, w := newCtrlContext(http.MethodGet, "/api/admin/resource-lookup?type=person&id=p1&message_id="+tc.msgID, "", nil)
			env.h.LookupResource(c)
			if w.Code != http.StatusNotFound {
				t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
			}
			errResp := decodePersonError(t, w.Body.Bytes())
			if errResp.ErrMsg != "消息不存在" {
				t.Errorf("error body = %+v", errResp)
			}
		})
	}

	// 非 person 类型不要求 message_id（回归）。
	seedDebugPerson(t, env, model.Person{ID: "p9", UserID: "u1", Name: "正常"})
	c, w := newCtrlContext(http.MethodGet, "/api/admin/resource-lookup?type=bad&id=x", "", nil)
	env.h.LookupResource(c)
	if w.Code != http.StatusNotFound || decodePersonError(t, w.Body.Bytes()).ErrMsg != "不支持的类型: bad" {
		t.Fatalf("non-person unknown type: %d %s", w.Code, w.Body.String())
	}
}

func TestMessageDebugHandler_PersonLookupDependencyNilAndDBErrors(t *testing.T) {
	env := setupPersonDebugEnv(t)
	seedDebugMessage(t, env, model.Message{ID: "msg1", UserID: "u1", ConversationID: "c1", Content: "问"})
	seedDebugPerson(t, env, model.Person{ID: "p1", UserID: "u1", Name: "常勇"})

	t.Run("personRepo nil", func(t *testing.T) {
		h := NewMessageDebugHandler(env.msgRepo, env.memRepo, env.noteRepo, env.costRepo, env.priceRepo, nil)
		c, w := newCtrlContext(http.MethodGet, "/api/admin/resource-lookup?type=person&id=p1&message_id=msg1", "", nil)
		h.LookupResource(c)
		if w.Code != http.StatusNotFound || decodePersonError(t, w.Body.Bytes()).ErrMsg != "人物不存在" {
			t.Fatalf("nil personRepo: %d %s", w.Code, w.Body.String())
		}
	})

	t.Run("msgRepo nil", func(t *testing.T) {
		h := NewMessageDebugHandler(nil, env.memRepo, env.noteRepo, env.costRepo, env.priceRepo, env.personRepo)
		c, w := newCtrlContext(http.MethodGet, "/api/admin/resource-lookup?type=person&id=p1&message_id=msg1", "", nil)
		h.LookupResource(c)
		if w.Code != http.StatusNotFound || decodePersonError(t, w.Body.Bytes()).ErrMsg != "消息不存在" {
			t.Fatalf("nil msgRepo: %d %s", w.Code, w.Body.String())
		}
	})

	t.Run("message owner query db error logs and 404", func(t *testing.T) {
		dropEnv := setupPersonDebugEnv(t)
		seedDebugMessage(t, dropEnv, model.Message{ID: "msg1", UserID: "u1", ConversationID: "c1", Content: "问"})
		if err := dropEnv.db.Migrator().DropTable(&model.Message{}); err != nil {
			t.Fatalf("drop messages: %v", err)
		}
		buf := logtest.Capture(t)
		c, w := newCtrlContext(http.MethodGet, "/api/admin/resource-lookup?type=person&id=p1&message_id=msg1", "", nil)
		dropEnv.h.LookupResource(c)
		if w.Code != http.StatusNotFound || decodePersonError(t, w.Body.Bytes()).ErrMsg != "消息不存在" {
			t.Fatalf("message query db error: %d %s", w.Code, w.Body.String())
		}
		if !strings.Contains(buf.String(), "[debug] person lookup message owner") {
			t.Errorf("expected owner lookup error log, got %q", buf.String())
		}
	})

	t.Run("person find by id db error logs and 404", func(t *testing.T) {
		dropEnv := setupPersonDebugEnv(t)
		seedDebugMessage(t, dropEnv, model.Message{ID: "msg1", UserID: "u1", ConversationID: "c1", Content: "问"})
		if err := dropEnv.db.Migrator().DropTable(&model.Person{}); err != nil {
			t.Fatalf("drop people: %v", err)
		}
		buf := logtest.Capture(t)
		c, w := newCtrlContext(http.MethodGet, "/api/admin/resource-lookup?type=person&id=p1&message_id=msg1", "", nil)
		dropEnv.h.LookupResource(c)
		if w.Code != http.StatusNotFound || decodePersonError(t, w.Body.Bytes()).ErrMsg != "人物不存在" {
			t.Fatalf("person find db error: %d %s", w.Code, w.Body.String())
		}
		if !strings.Contains(buf.String(), "[debug] person lookup by id failed") {
			t.Errorf("expected person lookup error log, got %q", buf.String())
		}
	})

	t.Run("person candidates list db error logs and 404", func(t *testing.T) {
		cbEnv := setupPersonDebugEnv(t)
		seedDebugMessage(t, cbEnv, model.Message{ID: "msg1", UserID: "u1", ConversationID: "c1", Content: "问"})
		count := 0
		name := "test:fail_people_list_" + t.Name()
		if err := cbEnv.db.Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
			if tx.Statement.Table == "people" {
				count++
				if count >= 2 {
					tx.AddError(errors.New("people list boom"))
				}
			}
		}); err != nil {
			t.Fatalf("register callback: %v", err)
		}
		buf := logtest.Capture(t)
		c, w := newCtrlContext(http.MethodGet, "/api/admin/resource-lookup?type=person&id=missing&message_id=msg1", "", nil)
		cbEnv.h.LookupResource(c)
		if w.Code != http.StatusNotFound || decodePersonError(t, w.Body.Bytes()).ErrMsg != "人物不存在" {
			t.Fatalf("candidate list db error: %d %s", w.Code, w.Body.String())
		}
		if !strings.Contains(buf.String(), "[debug] person lookup candidates failed") {
			t.Errorf("expected candidates lookup error log, got %q", buf.String())
		}
	})
}

func TestMessageDebugHandler_PersonLookupBatch(t *testing.T) {
	env := setupPersonDebugEnv(t)
	seedDebugMessage(t, env, model.Message{ID: "msg1", UserID: "u1", ConversationID: "c1", Content: "问"})
	seedDebugMessage(t, env, model.Message{ID: "msgU2", UserID: "u2", ConversationID: "c2", Content: "别人"})
	seedDebugPerson(t, env, model.Person{
		ID: "p1", UserID: "u1", Name: "常勇", Aliases: `["小勇"]`,
		Circle: "家人", Relation: "弟弟", IsCore: true, Summary: "摘要正文",
	})
	seedDebugPerson(t, env, model.Person{
		ID: "p2", UserID: "u1", Name: "常静", Aliases: `["小勇","静静"]`, Summary: "候选摘要",
	})
	seedDebugPerson(t, env, model.Person{ID: "p3", UserID: "u1", Name: "已忘", Status: model.PersonStatusForgotten})
	seedDebugPerson(t, env, model.Person{ID: "p5", UserID: "u2", Name: "别人", Aliases: `["小勇"]`})
	if err := env.db.Create(&model.UserMemory{
		ID: "m1", UserID: "u1", MemoryKey: "k", ContentHash: "h", MemoryValue: "记忆正文",
	}).Error; err != nil {
		t.Fatalf("seed memory: %v", err)
	}

	body := `[
		{"type":"person","id":"p1","message_id":"msg1"},
		{"type":"person","id":"静静","message_id":" msg1 "},
		{"type":"person","id":"p2","message_id":"missing"},
		{"type":"person","id":"p5","message_id":"msgU2"},
		{"type":"person","id":"p3","message_id":"msg1"},
		{"type":"memory","id":"m1"},
		{"type":"memory","id":"nope"}
	]`
	c, w := newCtrlContext(http.MethodPost, "/api/admin/resource-lookup/batch", body, nil)
	env.h.LookupResourcesBatch(c)
	if w.Code != http.StatusOK {
		t.Fatalf("batch status=%d body=%s", w.Code, w.Body.String())
	}
	results := decodeBatchResults(t, w.Body.Bytes())
	if len(results) != 7 {
		t.Fatalf("results len=%d %s", len(results), w.Body.String())
	}
	const p1Summary = "常勇（别名: 小勇） [家人] 弟弟 · 核心关系\n摘要正文"
	wantContent := []string{
		p1Summary,
		"候选:\n常静（别名: 小勇 / 静静）\n候选摘要",
		"(未找到)",
		"(未找到)",
		"(未找到)",
		"记忆正文",
		"(未找到)",
	}
	wantType := []string{"person", "person", "person", "person", "person", "memory", "memory"}
	wantID := []string{"p1", "静静", "p2", "p5", "p3", "m1", "nope"}
	for i, r := range results {
		if r["type"] != wantType[i] || r["id"] != wantID[i] || r["content"] != wantContent[i] {
			t.Errorf("result[%d] = %v, want type=%s id=%s content=%q", i, r, wantType[i], wantID[i], wantContent[i])
		}
		if len(r) != 3 {
			t.Errorf("result[%d] should only contain type/id/content, got %v", i, r)
		}
	}

	// batch 中 person 缺 message_id → 400（与单条一致）。
	c, w = newCtrlContext(http.MethodPost, "/api/admin/resource-lookup/batch", `[{"type":"person","id":"p1"}]`, nil)
	env.h.LookupResourcesBatch(c)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "person 查询必须带 message_id") {
		t.Fatalf("batch missing message_id should be 400: %d %s", w.Code, w.Body.String())
	}

	// 空数组：返回 results: []（非 null）。
	c, w = newCtrlContext(http.MethodPost, "/api/admin/resource-lookup/batch", `[]`, nil)
	env.h.LookupResourcesBatch(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"results":[]`) {
		t.Fatalf("empty batch: %d %s", w.Code, w.Body.String())
	}

	// 非法 JSON → 400。
	c, w = newCtrlContext(http.MethodPost, "/api/admin/resource-lookup/batch", `not-json`, nil)
	env.h.LookupResourcesBatch(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("bad json: %d %s", w.Code, w.Body.String())
	}
	if errResp := decodePersonError(t, w.Body.Bytes()); errResp.ErrMsg != "请求格式错误" || errResp.ErrorCode != 400 {
		t.Errorf("bad json error body = %+v", errResp)
	}
}
