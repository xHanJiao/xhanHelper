package service

import (
	"testing"
	"time"

	"gorm.io/gorm"

	"xhan-helper/internal/idgen"
	"xhan-helper/internal/model"
)

func peInitIDGen(t *testing.T) {
	t.Helper()
	if err := idgen.Init(1); err != nil {
		t.Fatalf("idgen init: %v", err)
	}
}

func peStrPtr(s string) *string        { return &s }
func peTimePtr(t time.Time) *time.Time { return &t }

// peCreatePerson 落一条人物卡（默认 active、aliases 为空数组）。
func peCreatePerson(t *testing.T, db *gorm.DB, p model.Person) model.Person {
	t.Helper()
	if p.Aliases == "" {
		p.Aliases = "[]"
	}
	if p.Status == "" {
		p.Status = model.PersonStatusActive
	}
	if err := db.Create(&p).Error; err != nil {
		t.Fatalf("seed person %s: %v", p.ID, err)
	}
	return p
}

// peCreateFact 落一条人物事实（默认 active/message 来源，quote_hash 自动计算）。
func peCreateFact(t *testing.T, db *gorm.DB, f model.PersonFact) model.PersonFact {
	t.Helper()
	if f.QuoteHash == "" {
		f.QuoteHash = PersonQuoteHash(f.Quote)
	}
	if f.Topic == "" {
		f.Topic = "其它"
	}
	if f.SourceType == "" {
		f.SourceType = model.PersonSourceMessage
	}
	if f.Status == "" {
		f.Status = model.PersonFactStatusActive
	}
	if f.SaidAt.IsZero() {
		f.SaidAt = time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	}
	if err := db.Create(&f).Error; err != nil {
		t.Fatalf("seed fact %s: %v", f.ID, err)
	}
	return f
}

// peCloseDB 关闭底层连接（用于触发各 repo 的错误分支）。
func peCloseDB(t *testing.T, db *gorm.DB) {
	t.Helper()
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get sql.DB: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close sql.DB: %v", err)
	}
}

func pePersonIDs(list []model.Person) []string {
	out := make([]string, 0, len(list))
	for _, p := range list {
		out = append(out, p.ID)
	}
	return out
}

func peFactIDs(list []model.PersonFact) []string {
	out := make([]string, 0, len(list))
	for _, f := range list {
		out = append(out, f.ID)
	}
	return out
}

func peIDSet(ids []string) map[string]bool {
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out
}

func peEqualStringSets(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	as, bs := peIDSet(a), peIDSet(b)
	for k := range as {
		if !bs[k] {
			return false
		}
	}
	return true
}
