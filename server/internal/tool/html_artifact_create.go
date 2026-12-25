package tool

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/google/uuid"

	"go.uber.org/zap"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/util/htmlpolicy"
)

func (t *HTMLArtifactTool) create(ec *ExecuteContext, args json.RawMessage) *Result {
	var req struct {
		ArtifactID string `json:"artifact_id"`
		Title      string `json:"title"`
		Summary    string `json:"summary"`
		Tags       string `json:"tags"`
		HTML       string `json:"html"`
	}
	if err := decodeArgs(args, &req); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	req.ArtifactID = strings.TrimSpace(req.ArtifactID)
	req.Title = strings.TrimSpace(req.Title)
	req.Summary = strings.TrimSpace(req.Summary)
	if strings.TrimSpace(req.HTML) == "" {
		return &Result{Success: false, Error: "html 必填"}
	}
	revising := req.ArtifactID != ""
	if !revising && (req.Title == "" || req.Summary == "") {
		return &Result{Success: false, Error: "新建页面时 title / summary 必填"}
	}
	// 改版：标题/摘要不传就沿用旧页——它们描述「这一页是什么」，不是「这次改了什么」。
	// 先取旧值再校验长度，模型不用为沿用的旧值负责。
	var oldTags string
	oldPolicyVersion := htmlpolicy.PolicyV0
	if revising {
		old, err := t.repo.GetMeta(ec.Ctx, ec.UserID, req.ArtifactID)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return &Result{Success: false, Error: fmt.Sprintf("要改的页面 %s 不存在（可能已被删除）；如果要做新的一页，就别传 artifact_id", req.ArtifactID)}
			}
			logging.L().Error(fmt.Sprintf("[html] get meta id=%s user=%s", req.ArtifactID, ec.UserID), zap.Error(err))
			return &Result{Success: false, Error: fmt.Sprintf("查页面失败: %v", err)}
		}
		if req.Title == "" {
			req.Title = old.Title
		}
		if req.Summary == "" {
			req.Summary = old.Summary
		}
		oldTags = old.Tags
		oldPolicyVersion = htmlpolicy.PolicyVersion(old.PolicyVersion)
	}
	// 标签：新建必填；改版不传＝沿用旧页，旧页本来没有标签时这次必须补（存量老页的补标签口）。
	var tags string
	if revising {
		if strings.TrimSpace(req.Tags) == "" {
			if oldTags == "" {
				return &Result{Success: false, Error: "这页还没有标签：改版时请一起传 tags（1–5 个，半角逗号分隔），正好把老页补上"}
			}
			tags = oldTags
		} else {
			v, msg := validateArtifactTags(req.Tags)
			if msg != "" {
				return &Result{Success: false, Error: msg}
			}
			tags = v
		}
	} else {
		v, msg := validateArtifactTags(req.Tags)
		if msg != "" {
			return &Result{Success: false, Error: msg}
		}
		tags = v
	}
	if utf8.RuneCountInString(req.Title) > maxArtifactTitleLen {
		return &Result{Success: false, Error: fmt.Sprintf("title 超过 %d 字", maxArtifactTitleLen)}
	}
	if utf8.RuneCountInString(req.Summary) > maxArtifactSumLen {
		return &Result{Success: false, Error: fmt.Sprintf("summary 超过 %d 字", maxArtifactSumLen)}
	}
	if ec.ConvID == "" {
		return &Result{Success: false, Error: "当前没有会话上下文，无法生成页面"}
	}

	// 先校验、清洗，再扣配额：截断是最常见的失败（全链路没有 finish_reason 处理），
	// 失败也扣次数会让模型连撞三次后整轮报废。
	// 新页面固定 Profile v1；老页面（v0）整页改版保持 v0（不升级，旧 source_html 里的 script 不复活）。
	policyVersion := htmlpolicy.PolicyV1
	if revising {
		policyVersion = oldPolicyVersion
	}
	clean, imageIDs, err := t.preparePageForPolicy(ec, req.HTML, policyVersion)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	// 配额在这里判（清洗之后）：最坏情况是本轮第 4 次 create 先读了几张图才被拒，
	// 这是拿到"失败不扣配额"的代价，换的是截断重试不会把一轮额度耗光。
	if !t.allowOne(ec.TurnID) {
		return &Result{Success: false, Error: fmt.Sprintf("本轮已生成 %d 张页面，够了；如需更多请先问用户", maxArtifactsPerTurn)}
	}

	id := req.ArtifactID
	if id == "" {
		id = uuid.NewString()
	}
	// 同一页面的「写正文 + 同步引用」串行化：否则两个请求交错时，refs 可能停在旧正文上。
	// shortcut: 进程内锁，单实例部署够用；多实例要换成 DB 行锁（按 artifact id）。
	unlock := t.writeMu.lock(id)
	defer unlock()

	if revising {
		// 「改这一版」：原地覆盖，不新建行（见 design §4.2）。
		// 找不到就报错而不是偷偷新建：静默新建正是「改一次多一张」的来源。
		ok, err := t.repo.UpdateCanonical(ec.Ctx, ec.UserID, id, req.Title, req.Summary, tags, clean, req.HTML)
		if err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("保存页面失败: %v", err)}
		}
		if !ok {
			return &Result{Success: false, Error: fmt.Sprintf("要改的页面 %s 不存在（可能已被删除）；如果要做新的一页，就别传 artifact_id", id)}
		}
	} else {
		a := &model.Artifact{
			ID:             id,
			UserID:         ec.UserID,
			ConversationID: ec.ConvID,
			Title:          req.Title,
			Summary:        req.Summary,
			Tags:           tags,
			SourceHTML:     req.HTML,
		}
		if err := t.repo.SaveCanonical(ec.Ctx, a, clean); err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("保存页面失败: %v", err)}
		}
	}

	// 页面入库后 pin 住用到的图：存在 image_refs 里就不参与 TTL 清理；
	// MarkReferenced 继续刷新 last_used_at，作为解绑后的 15 天缓冲。
	// 失败只影响"以后还能不能用同一张图"，页面正文是引用，本次结果不受影响。
	t.syncImageRefs(ec, id, imageIDs)

	out := map[string]any{
		"artifact_id": id,
		"type":        model.ArtifactTypeHTML,
		"title":       req.Title,
		"summary":     req.Summary,
		"tags":        tags,
	}
	// 大页整页覆盖时顺手推一把：下次改文字走 patch，别重传整页（docs/design/html-artifact/fine-grained-edit.md §4.7）
	if revising && len(req.HTML) > 10<<10 {
		out["tip"] = "下次改文字用 html.patch（先 get view=\"outline\" 拿 nid），不要重传整页"
	}
	return resultJSON(out)
}

// allowOne — 单轮配额。turnCount 只增不减会脏，按 TTL 顺手清一遍。
func (t *HTMLArtifactTool) allowOne(turnID string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	for k, v := range t.turnCount {
		if now.Sub(v.at) > turnCounterTTL {
			delete(t.turnCount, k)
		}
	}
	c := t.turnCount[turnID]
	if c.n >= maxArtifactsPerTurn {
		return false
	}
	c.n++
	c.at = now
	t.turnCount[turnID] = c
	return true
}
