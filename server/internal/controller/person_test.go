package controller

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

type personTestEnv struct {
	db     *gorm.DB
	people *service.PersonRepo
	facts  *service.PersonFactRepo
	h      *PersonHandler
	r      *gin.Engine
}

func newPersonTestEnv(t *testing.T) *personTestEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.Person{}, &model.PersonFact{})
	people := service.NewPersonRepo(db)
	facts := service.NewPersonFactRepo(db)
	h := NewPersonHandler(people, facts)
	r := gin.New()
	r.GET("/api/persons", func(c *gin.Context) {
		c.Set("user_id", c.Query("as"))
		h.ListPersons(c)
	})
	r.GET("/api/persons/:id", func(c *gin.Context) {
		c.Set("user_id", c.Query("as"))
		h.GetPerson(c)
	})
	return &personTestEnv{db: db, people: people, facts: facts, h: h, r: r}
}

func (e *personTestEnv) seedPerson(t *testing.T, p model.Person) {
	t.Helper()
	if p.Status == "" {
		p.Status = model.PersonStatusActive
	}
	if err := e.db.Create(&p).Error; err != nil {
		t.Fatalf("seed person %s: %v", p.ID, err)
	}
}

func (e *personTestEnv) seedFact(t *testing.T, f model.PersonFact) {
	t.Helper()
	if f.QuoteHash == "" {
		f.QuoteHash = service.PersonQuoteHash(f.Quote)
	}
	if f.Status == "" {
		f.Status = model.PersonFactStatusActive
	}
	if f.SourceType == "" {
		f.SourceType = model.PersonSourceMessage
	}
	if err := e.db.Create(&f).Error; err != nil {
		t.Fatalf("seed fact %s: %v", f.ID, err)
	}
}

func (e *personTestEnv) get(t *testing.T, target string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	e.r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
	return w
}

func TestPersonHandler_List(t *testing.T) {
	env := newPersonTestEnv(t)
	now := time.Now().UTC().Truncate(time.Second)
	tOld := now.Add(-3 * time.Hour)
	eventID := "e1"
	env.seedPerson(t, model.Person{ID: "p1", UserID: "u1", Name: "常勇", Aliases: `["阿勇"]`, Circle: "家人", Relation: "弟弟", IsCore: true, Summary: "常勇是弟弟", LastMentionedAt: &now})
	env.seedPerson(t, model.Person{ID: "p2", UserID: "u1", Name: "林兰", Aliases: "", Summary: "同事"})
	env.seedPerson(t, model.Person{ID: "p3", UserID: "u1", Name: "脏别名", Aliases: "not-json", Summary: "旧记录"})
	env.seedPerson(t, model.Person{ID: "p4", UserID: "u1", Name: "已合并", Status: model.PersonStatusMerged})
	env.seedPerson(t, model.Person{ID: "p5", UserID: "u1", Name: "已忘掉", Status: model.PersonStatusForgotten})
	env.seedPerson(t, model.Person{ID: "p6", UserID: "u2", Name: "别人的"})
	// p1 两条 active + 一条 removed；p2 无事实。
	env.seedFact(t, model.PersonFact{ID: "f1", UserID: "u1", PersonID: "p1", Quote: "常勇是我弟弟", SaidAt: now, EventID: &eventID})
	env.seedFact(t, model.PersonFact{ID: "f2", UserID: "u1", PersonID: "p1", Quote: "常勇在西安", SaidAt: eventIDTime(now, -time.Hour)})
	env.seedFact(t, model.PersonFact{ID: "f3", UserID: "u1", PersonID: "p1", Quote: "已移除", SaidAt: now, Status: model.PersonFactStatusRemoved})
	if err := env.db.Model(&model.Person{}).Where("id IN ?", []string{"p2", "p3"}).UpdateColumn("updated_at", tOld).Error; err != nil {
		t.Fatalf("set updated_at: %v", err)
	}

	w := env.get(t, "/api/persons?as=u1")
	if w.Code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), `"aliases":null`) {
		t.Fatalf("aliases must be [] not null: %s", w.Body.String())
	}
	var listEnv struct {
		Data struct {
			Items []personListItem `json:"items"`
			Total int              `json:"total"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listEnv); err != nil {
		t.Fatalf("unmarshal list: %v", err)
	}
	if listEnv.Data.Total != 3 || len(listEnv.Data.Items) != 3 {
		t.Fatalf("list total/items = %d/%d: %s", listEnv.Data.Total, len(listEnv.Data.Items), w.Body.String())
	}
	// 核心优先；同优先级按 updated_at 倒序（p2/p3 相同时间，id DESC → p3 在前）。
	if listEnv.Data.Items[0].ID != "p1" || listEnv.Data.Items[1].ID != "p3" || listEnv.Data.Items[2].ID != "p2" {
		t.Fatalf("order wrong: %+v", listEnv.Data.Items)
	}
	first := listEnv.Data.Items[0]
	if first.Name != "常勇" || first.Relation != "弟弟" || first.Circle != "家人" || !first.IsCore || first.FactCount != 2 {
		t.Fatalf("p1 item wrong: %+v", first)
	}
	if len(first.Aliases) != 1 || first.Aliases[0] != "阿勇" {
		t.Fatalf("p1 aliases = %v", first.Aliases)
	}
	if first.LastMentionedAt == nil || !first.LastMentionedAt.Equal(now) {
		t.Fatalf("p1 last_mentioned_at = %v", first.LastMentionedAt)
	}
	if listEnv.Data.Items[2].Aliases == nil || len(listEnv.Data.Items[2].Aliases) != 0 {
		t.Fatalf("empty aliases should be []: %+v", listEnv.Data.Items[2])
	}
	if listEnv.Data.Items[1].Aliases == nil || len(listEnv.Data.Items[1].Aliases) != 0 {
		t.Fatalf("dirty aliases should degrade to []: %+v", listEnv.Data.Items[1])
	}

	// 分页：limit=1&offset=1 返回总数 3 与第二页一项；非法 offset 按第一页。
	w = env.get(t, "/api/persons?as=u1&limit=1&offset=1")
	if w.Code != http.StatusOK {
		t.Fatalf("paged status=%d body=%s", w.Code, w.Body.String())
	}
	var pagedEnv struct {
		Data struct {
			Items []personListItem `json:"items"`
			Total int              `json:"total"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &pagedEnv); err != nil {
		t.Fatalf("unmarshal paged: %v", err)
	}
	if pagedEnv.Data.Total != 3 || len(pagedEnv.Data.Items) != 1 || pagedEnv.Data.Items[0].ID != "p3" {
		t.Fatalf("paged = %+v", pagedEnv.Data)
	}
	w = env.get(t, "/api/persons?as=u1&limit=1&offset=bad")
	if w.Code != http.StatusOK {
		t.Fatalf("bad offset status=%d", w.Code)
	}
	_ = json.Unmarshal(w.Body.Bytes(), &pagedEnv)
	if len(pagedEnv.Data.Items) != 1 || pagedEnv.Data.Items[0].ID != "p1" {
		t.Fatalf("bad offset should fall back page 1: %+v", pagedEnv.Data)
	}
	w = env.get(t, "/api/persons?as=u1&limit=1&offset=-3")
	if w.Code != http.StatusOK {
		t.Fatalf("negative offset status=%d", w.Code)
	}
	_ = json.Unmarshal(w.Body.Bytes(), &pagedEnv)
	if len(pagedEnv.Data.Items) != 1 || pagedEnv.Data.Items[0].ID != "p1" {
		t.Fatalf("negative offset should fall back page 1: %+v", pagedEnv.Data)
	}

	// 跨用户隔离。
	w = env.get(t, "/api/persons?as=u2")
	var u2Env struct {
		Data struct {
			Items []personListItem `json:"items"`
			Total int              `json:"total"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &u2Env); err != nil {
		t.Fatalf("unmarshal u2: %v", err)
	}
	if u2Env.Data.Total != 1 || len(u2Env.Data.Items) != 1 || u2Env.Data.Items[0].ID != "p6" {
		t.Fatalf("u2 list = %+v", u2Env.Data)
	}

	// 没有任何人物卡：items 返回 [] 不是 null。
	w = env.get(t, "/api/persons?as=u3")
	if w.Code != http.StatusOK {
		t.Fatalf("empty list status=%d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"items":[]`) || strings.Contains(w.Body.String(), `"items":null`) {
		t.Fatalf("empty list must return items=[]: %s", w.Body.String())
	}
}

func eventIDTime(t time.Time, d time.Duration) time.Time { return t.Add(d) }

func TestPersonHandler_Get(t *testing.T) {
	env := newPersonTestEnv(t)
	now := time.Now().UTC().Truncate(time.Second)
	eventID := "e1"
	env.seedPerson(t, model.Person{ID: "p1", UserID: "u1", Name: "常勇", Aliases: `["阿勇","小勇"]`, Circle: "家人", Relation: "弟弟", IsCore: true, Summary: "常勇是弟弟", LastMentionedAt: &now})
	env.seedPerson(t, model.Person{ID: "p2", UserID: "u1", Name: "林兰", Aliases: "", Summary: "同事"})
	env.seedPerson(t, model.Person{ID: "p3", UserID: "u1", Name: "已合并", Status: model.PersonStatusMerged})
	env.seedPerson(t, model.Person{ID: "p4", UserID: "u1", Name: "已忘掉", Status: model.PersonStatusForgotten})
	env.seedPerson(t, model.Person{ID: "p5", UserID: "u2", Name: "别人的"})
	// 三条 active fact，said_at 不同：f2 最新，f1/f3 同时间按 id DESC（f3 在 f1 前）。
	env.seedFact(t, model.PersonFact{ID: "f1", UserID: "u1", PersonID: "p1", Quote: "最早", Topic: "家庭", SaidAt: now.Add(-2 * time.Hour)})
	env.seedFact(t, model.PersonFact{ID: "f2", UserID: "u1", PersonID: "p1", Quote: "最新", SaidAt: now, EventID: &eventID})
	env.seedFact(t, model.PersonFact{ID: "f3", UserID: "u1", PersonID: "p1", Quote: "中间", SaidAt: now.Add(-time.Hour)})

	w := env.get(t, "/api/persons/p1?as=u1")
	if w.Code != http.StatusOK {
		t.Fatalf("detail status=%d body=%s", w.Code, w.Body.String())
	}
	var gotEnv struct {
		Data struct {
			ID        string           `json:"id"`
			Name      string           `json:"name"`
			Aliases   []string         `json:"aliases"`
			Circle    string           `json:"circle"`
			Relation  string           `json:"relation"`
			IsCore    bool             `json:"is_core"`
			Summary   string           `json:"summary"`
			FactTotal int              `json:"fact_total"`
			Facts     []personFactItem `json:"facts"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &gotEnv); err != nil {
		t.Fatalf("unmarshal detail: %v", err)
	}
	d := gotEnv.Data
	if d.ID != "p1" || d.Name != "常勇" || d.Circle != "家人" || d.Relation != "弟弟" || !d.IsCore || d.Summary != "常勇是弟弟" {
		t.Fatalf("detail = %+v", d)
	}
	if len(d.Aliases) != 2 || d.Aliases[0] != "阿勇" || d.Aliases[1] != "小勇" {
		t.Fatalf("aliases = %v", d.Aliases)
	}
	if d.FactTotal != 3 || len(d.Facts) != 3 {
		t.Fatalf("facts total/count = %d/%d", d.FactTotal, len(d.Facts))
	}
	if d.Facts[0].ID != "f2" || d.Facts[1].ID != "f3" || d.Facts[2].ID != "f1" {
		t.Fatalf("facts order wrong: %+v", d.Facts)
	}
	if d.Facts[0].EventID == nil || *d.Facts[0].EventID != "e1" || d.Facts[0].SourceType != model.PersonSourceMessage {
		t.Fatalf("fact fields wrong: %+v", d.Facts[0])
	}
	if d.Facts[1].EventID != nil {
		t.Fatalf("fact without event should omit event_id: %+v", d.Facts[1])
	}

	// facts 分页：facts_limit=1&facts_offset=1，fact_total 仍是 3。
	w = env.get(t, "/api/persons/p1?as=u1&facts_limit=1&facts_offset=1")
	if w.Code != http.StatusOK {
		t.Fatalf("paged detail status=%d body=%s", w.Code, w.Body.String())
	}
	_ = json.Unmarshal(w.Body.Bytes(), &gotEnv)
	if gotEnv.Data.FactTotal != 3 || len(gotEnv.Data.Facts) != 1 || gotEnv.Data.Facts[0].ID != "f3" {
		t.Fatalf("paged facts = %+v", gotEnv.Data)
	}
	if gotEnv.Data.Name != "常勇" || gotEnv.Data.Aliases == nil {
		t.Fatalf("paged detail should keep header fields: %+v", gotEnv.Data)
	}

	// 空 aliases / 空 facts 返回 [] 不返 null。
	w = env.get(t, "/api/persons/p2?as=u1")
	if w.Code != http.StatusOK {
		t.Fatalf("p2 detail status=%d body=%s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	if strings.Contains(body, `"aliases":null`) || strings.Contains(body, `"facts":null`) {
		t.Fatalf("empty aliases/facts must be []: %s", body)
	}

	// 404：不存在 / merged / forgotten / 别人的卡。
	for _, target := range []string{
		"/api/persons/missing?as=u1",
		"/api/persons/p3?as=u1",
		"/api/persons/p4?as=u1",
		"/api/persons/p1?as=u2",
	} {
		w = env.get(t, target)
		if w.Code != http.StatusNotFound {
			t.Fatalf("%s status=%d want 404 body=%s", target, w.Code, w.Body.String())
		}
	}
}

func failCountQueries(t *testing.T, env *personTestEnv, table string) {
	t.Helper()
	cb := "test_fail_count_" + table
	if err := env.db.Callback().Query().Before("gorm:query").Register(cb, func(tx *gorm.DB) {
		if tx.Statement.Table == table {
			if _, ok := tx.Statement.Dest.(*int64); ok {
				tx.AddError(errors.New("forced count failure"))
			}
		}
	}); err != nil {
		t.Fatalf("register callback: %v", err)
	}
}

func TestPersonHandler_RepoErrorsReturn500(t *testing.T) {
	// 列表 ListActiveForPanel 失败（表缺失）→ 500。
	env := newPersonTestEnv(t)
	if err := env.db.Migrator().DropTable(&model.Person{}); err != nil {
		t.Fatalf("drop people: %v", err)
	}
	w := env.get(t, "/api/persons?as=u1")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("list error status=%d want 500 body=%s", w.Code, w.Body.String())
	}

	// 列表 CountActive 失败 → 500。
	envCount := newPersonTestEnv(t)
	envCount.seedPerson(t, model.Person{ID: "p1", UserID: "u1", Name: "常勇"})
	failCountQueries(t, envCount, "people")
	w = envCount.get(t, "/api/persons?as=u1")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("list count error status=%d want 500 body=%s", w.Code, w.Body.String())
	}

	// 列表 CountAllByPersonIDs 失败（facts 表缺失）→ 500。
	envFactsCount := newPersonTestEnv(t)
	envFactsCount.seedPerson(t, model.Person{ID: "p1", UserID: "u1", Name: "常勇"})
	if err := envFactsCount.db.Migrator().DropTable(&model.PersonFact{}); err != nil {
		t.Fatalf("drop facts: %v", err)
	}
	w = envFactsCount.get(t, "/api/persons?as=u1")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("list counts error status=%d want 500 body=%s", w.Code, w.Body.String())
	}

	// 详情 FindActiveByID 失败（表缺失）→ 500。
	envGet := newPersonTestEnv(t)
	if err := envGet.db.Migrator().DropTable(&model.Person{}); err != nil {
		t.Fatalf("drop people: %v", err)
	}
	w = envGet.get(t, "/api/persons/p1?as=u1")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("detail error status=%d want 500 body=%s", w.Code, w.Body.String())
	}

	// 详情 ListActiveByPerson 失败（facts 表缺失）→ 500。
	env2 := newPersonTestEnv(t)
	env2.seedPerson(t, model.Person{ID: "p1", UserID: "u1", Name: "常勇"})
	if err := env2.db.Migrator().DropTable(&model.PersonFact{}); err != nil {
		t.Fatalf("drop facts: %v", err)
	}
	w = env2.get(t, "/api/persons/p1?as=u1")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("detail facts error status=%d want 500 body=%s", w.Code, w.Body.String())
	}

	// 详情 CountActive facts 失败 → 500。
	env2Count := newPersonTestEnv(t)
	env2Count.seedPerson(t, model.Person{ID: "p1", UserID: "u1", Name: "常勇"})
	failCountQueries(t, env2Count, "person_facts")
	w = env2Count.get(t, "/api/persons/p1?as=u1")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("detail count error status=%d want 500 body=%s", w.Code, w.Body.String())
	}
}

func TestParsePersonFactsPaging(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		query      string
		wantLimit  int
		wantOffset int
	}{
		{"", 50, 0},
		{"facts_limit=10&facts_offset=5", 10, 5},
		{"facts_limit=999&facts_offset=-1", 200, 0},
		{"facts_limit=bad&facts_offset=bad", 50, 0},
		{"facts_limit=-5&facts_offset=3", 50, 3},
		// 详情只认 facts_limit，不读列表的 limit。
		{"limit=7", 50, 0},
	}
	for _, tc := range cases {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/persons/p1?"+tc.query, nil)
		limit, offset := parsePersonFactsPaging(c)
		if limit != tc.wantLimit || offset != tc.wantOffset {
			t.Fatalf("query %q => (%d,%d) want (%d,%d)", tc.query, limit, offset, tc.wantLimit, tc.wantOffset)
		}
	}
}
