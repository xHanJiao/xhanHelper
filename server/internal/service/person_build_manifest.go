package service

import "xhan-helper/internal/model"

// PersonRowDiff — 人物卡完整 before/after 快照（回滚用）。
type PersonRowDiff struct {
	Before model.Person `json:"before"`
	After  model.Person `json:"after"`
}

// PersonFactRowDiff — 人物事实完整 before/after 快照。
type PersonFactRowDiff struct {
	Before model.PersonFact `json:"before"`
	After  model.PersonFact `json:"after"`
}

// ProfileFactRowDiff — 画像事实完整 before/after 快照。
type ProfileFactRowDiff struct {
	Before model.UserProfileFact `json:"before"`
	After  model.UserProfileFact `json:"after"`
}

// PersonBuildManifest — person-build 单用户 run 的完整 manifest（全部行快照 + after canonical hash）。
// AfterHashes 按 "table:id" 存写入后从 DB 回读计算的 canonical hash（回滚冲突检查）。
type PersonBuildManifest struct {
	CreatedPeople            []model.Person          `json:"created_people,omitempty"`
	UpdatedPeople            []PersonRowDiff         `json:"updated_people,omitempty"`
	CreatedFacts             []model.PersonFact      `json:"created_facts,omitempty"`
	UpdatedFacts             []PersonFactRowDiff     `json:"updated_facts,omitempty"`
	CreatedPersonTopics      []model.PersonTopic     `json:"created_person_topics,omitempty"`
	CreatedProfileFacts      []model.UserProfileFact `json:"created_profile_facts,omitempty"`
	UpdatedProfileFacts      []ProfileFactRowDiff    `json:"updated_profile_facts,omitempty"`
	SourceImportantRelations []model.UserProfileFact `json:"source_important_relations,omitempty"`
	AfterHashes              map[string]string       `json:"after_hashes,omitempty"`
}

// HashKey — manifest AfterHashes 键。
func HashKey(table, id string) string { return table + ":" + id }
