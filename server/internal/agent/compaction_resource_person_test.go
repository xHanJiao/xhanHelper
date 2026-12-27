package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"xhan-helper/internal/agent/ctxresource"
	"xhan-helper/internal/config"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func TestCompactionResource_InheritLoadsActivePeopleAndFilters(t *testing.T) {
	mock := &compactMockLLM{}
	o, _, _, db := setupCompactionEnv(t, mock)
	seedCompactionConv(t, db, "c-inherit-people")
	if err := db.AutoMigrate(&model.Person{}); err != nil {
		t.Fatalf("migrate people: %v", err)
	}
	if err := db.Create(&model.Person{ID: "p-active", UserID: "u1", Name: "常勇", Aliases: "[]", Status: model.PersonStatusActive, IsCore: true}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Person{ID: "p-gone", UserID: "u1", Name: "旧人", Aliases: "[]", Status: model.PersonStatusForgotten}).Error; err != nil {
		t.Fatal(err)
	}
	o.personRepo = service.NewPersonRepo(db)
	o.personCfg = config.DefaultPersonConfig()

	prevSnap := &ctxresource.Snapshot{
		V: 1,
		People: []ctxresource.Person{
			{ID: "p-active", Name: "常勇", Summary: "保留"},
			{ID: "p-gone", Name: "旧人", Summary: "应被滤掉"},
		},
		CoreRelations: []ctxresource.CoreRelation{{ID: "p-active", Name: "常勇", Circle: "家人", Relation: "弟弟"}},
	}
	prevJSON, err := ctxresource.MarshalSnapshot(prevSnap)
	if err != nil {
		t.Fatalf("marshal prev: %v", err)
	}
	job := compactionJob{userID: "u1", conversationID: "c-inherit-people"}
	through := &model.Message{ID: "a1", CreatedAt: time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)}
	snap, rendered, err := o.buildCompactionResourceSnapshot(context.Background(), job,
		&model.ConversationCompaction{ResourceExtra: &prevJSON}, through, nil)
	if err != nil {
		t.Fatalf("inherit snapshot: %v", err)
	}
	if len(snap.People) != 1 || snap.People[0].ID != "p-active" {
		t.Fatalf("forgotten person should be filtered from inherited snapshot: %+v", snap.People)
	}
	if !snap.ActivePersonIDsLoaded || len(snap.ActivePersonIDs) != 1 || snap.ActivePersonIDs[0] != "p-active" {
		t.Fatalf("active person ids should be loaded: loaded=%v ids=%+v", snap.ActivePersonIDsLoaded, snap.ActivePersonIDs)
	}
	if len(snap.CoreRelations) != 0 {
		t.Fatalf("checkpoint snapshot must not persist core relations: %+v", snap.CoreRelations)
	}
	if strings.Contains(rendered, "p-gone") || strings.Contains(rendered, "应被滤掉") || strings.Contains(rendered, "core_relations") {
		t.Fatalf("rendered snapshot leaked filtered people or core relations: %s", rendered)
	}

	// dropped == 0 branch: prev only contains active people.
	activeOnly := &ctxresource.Snapshot{V: 1, People: []ctxresource.Person{{ID: "p-active", Name: "常勇"}}}
	activeJSON, _ := ctxresource.MarshalSnapshot(activeOnly)
	snap2, _, err := o.buildCompactionResourceSnapshot(context.Background(), job,
		&model.ConversationCompaction{ResourceExtra: &activeJSON}, through, nil)
	if err != nil || len(snap2.People) != 1 || snap2.People[0].ID != "p-active" {
		t.Fatalf("active-only inherit snapshot wrong: %+v err=%v", snap2.People, err)
	}

	// personRepo == nil -> warn + keep people unfiltered.
	o.personRepo = nil
	snap3, _, err := o.buildCompactionResourceSnapshot(context.Background(), job,
		&model.ConversationCompaction{ResourceExtra: &prevJSON}, through, nil)
	if err != nil {
		t.Fatalf("nil personRepo inherit: %v", err)
	}
	if len(snap3.People) != 2 || snap3.ActivePersonIDsLoaded {
		t.Fatalf("nil personRepo should keep checkpoint people unfiltered: %+v loaded=%v", snap3.People, snap3.ActivePersonIDsLoaded)
	}

	// ListActivePersonIDs error propagates.
	oErr, _, _, dbErr := setupCompactionEnv(t, &compactMockLLM{})
	seedCompactionConv(t, dbErr, "c-inherit-err")
	oErr.personRepo = service.NewPersonRepo(dbErr) // people table not migrated -> query error
	oErr.personCfg = config.DefaultPersonConfig()
	_, _, err = oErr.buildCompactionResourceSnapshot(context.Background(),
		compactionJob{userID: "u1", conversationID: "c-inherit-err"},
		&model.ConversationCompaction{ResourceExtra: &prevJSON}, through, nil)
	if err == nil || !strings.Contains(err.Error(), "list active person ids for inherit snapshot") {
		t.Fatalf("active ids error must propagate: %v", err)
	}
}
