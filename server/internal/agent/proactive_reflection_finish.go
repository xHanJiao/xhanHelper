package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"go.uber.org/zap"

	"xhan-helper/internal/config"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

const reflectionDefaultTitle = "主动发现"

// decideProactiveReflectionFinish reflection 收尾裁决（失败收敛为 silent/failed，不抛未处理错误）。
func decideProactiveReflectionFinish(ctx context.Context, rawArgs json.RawMessage, run *model.ProactiveRun, snap *model.ProactiveConfigSnapshot, now time.Time, repo *service.ProactiveRepo, cfg config.ProactiveReflectionConfig) (*proactiveDecision, *tool.Result) {
	invalid := func(detail string) (*proactiveDecision, *tool.Result) {
		dec := &proactiveDecision{state: model.ProactiveRunFailed, errCode: "finish_invalid", errorText: "finish_invalid: " + detail}
		return dec, &tool.Result{Success: false, Error: "invalid proactive_finish: " + detail}
	}
	silent := func(reason string) (*proactiveDecision, *tool.Result) {
		dec := &proactiveDecision{state: model.ProactiveRunSilent, errCode: reason, summary: truncateRunesStr(reason, 1000)}
		return dec, &tool.Result{Success: true, Data: json.RawMessage(`{"accepted":true,"state":"silent"}`)}
	}
	var a struct {
		Outcome   string   `json:"outcome"`
		Title     string   `json:"title"`
		CardTitle string   `json:"card_title"` // 忽略：reflection 卡片标题取 title，避免模型误带被判 failed
		CardBody  string   `json:"card_body"`
		Summary   string   `json:"summary"`
		Sources   []string `json:"sources"`
		Need      *struct {
			Kind     string `json:"kind"`
			Question string `json:"question"`
		} `json:"need"`
		FollowUp *struct {
			EventID          string `json:"event_id"`
			Importance       string `json:"importance"`
			ImportanceReason string `json:"importance_reason"`
		} `json:"follow_up"`
		Error string          `json:"error"`
		Retry json.RawMessage `json:"retry"`
	}
	trimmed := bytes.TrimSpace(rawArgs)
	if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&a); err != nil {
			return invalid("参数解析失败: " + truncateRunesStr(err.Error(), 160))
		}
	}
	outcome := strings.TrimSpace(a.Outcome)
	summary := truncateRunesStr(strings.TrimSpace(a.Summary), 2000)
	title := truncateRunesStr(strings.TrimSpace(a.Title), 100)
	if title == "" {
		title = reflectionDefaultTitle
	}
	cardTitle := cleanCardCopy(title, 24)
	cardBody := cleanCardCopy(a.CardBody, 80)
	switch outcome {
	case "done":
		if summary == "" {
			return silent("missing_summary")
		}
		if len(a.Sources) == 0 {
			return silent("missing_sources")
		}
		if len(a.Sources) > 5 {
			return silent("invalid_sources")
		}
		seen := make(map[string]bool)
		var sources []string
		for _, raw := range a.Sources {
			s := strings.TrimSpace(raw)
			if s == "" {
				continue
			}
			if utf8.RuneCountInString(s) > 2000 {
				return silent("invalid_sources")
			}
			u, err := url.ParseRequestURI(s)
			if err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") || strings.TrimSpace(u.Host) == "" {
				return silent("invalid_sources")
			}
			if !seen[s] {
				seen[s] = true
				sources = append(sources, s)
			}
		}
		if len(sources) == 0 {
			return silent("missing_sources")
		}
		body := summary + "\n\n来源：\n- " + strings.Join(sources, "\n- ")
		dec := &proactiveDecision{
			state:             model.ProactiveRunDone,
			summary:           summary,
			deliveryKind:      model.ProactiveDeliveryResult,
			deliveryTitle:     title,
			deliveryBody:      body,
			deliveryCardTitle: cardTitle,
			deliveryCardBody:  cardBody,
		}
		return dec, &tool.Result{Success: true, Data: json.RawMessage(`{"accepted":true}`)}
	case "need_user":
		if summary == "" {
			return silent("missing_summary")
		}
		if a.Need == nil {
			return silent("missing_need")
		}
		if strings.TrimSpace(a.Need.Kind) != "info" {
			return silent("kind_not_allowed")
		}
		question := truncateRunesStr(strings.TrimSpace(a.Need.Question), 1000)
		if question == "" {
			return silent("missing_question")
		}
		if a.FollowUp == nil {
			return silent("missing_follow_up")
		}
		eventID := strings.TrimSpace(a.FollowUp.EventID)
		if eventID == "" {
			return silent("missing_event_id")
		}
		if utf8.RuneCountInString(eventID) > 64 {
			return silent("invalid_event_id")
		}
		importance := strings.TrimSpace(a.FollowUp.Importance)
		if importance == "" {
			importance = "normal"
		}
		if importance != "normal" && importance != "high" {
			return silent("invalid_importance")
		}
		reason := truncateRunesStr(strings.TrimSpace(a.FollowUp.ImportanceReason), 200)
		if importance == "high" && reason == "" {
			return silent("missing_importance_reason")
		}
		if repo == nil {
			logging.L().Error("[proactive] reflection followup check missing repo")
			dec := &proactiveDecision{state: model.ProactiveRunFailed, errCode: "reflection_followup_check_failed", errorText: "reflection_followup_check_failed"}
			return dec, &tool.Result{Success: false, Error: "reflection followup check unavailable"}
		}
		ok, reasonCode, err := repo.ValidateReflectionFollowUp(ctx, run.UserID, now, service.ReflectionFollowUpCheck{
			EventID: eventID, Importance: importance, Reason: reason,
		}, cfg.FollowUpSoftDays, cfg.FollowUpHardDays)
		if err != nil {
			logging.L().Error("[proactive] validate reflection followup failed", zap.String("run_id", shortRunID(run.ID)), zap.Error(err))
			dec := &proactiveDecision{state: model.ProactiveRunFailed, errCode: "reflection_followup_check_failed", errorText: "reflection_followup_check_failed"}
			return dec, &tool.Result{Success: false, Error: "reflection followup check failed"}
		}
		if !ok {
			return silent(reasonCode)
		}
		refKey := service.FollowUpRefKey(eventID)
		dec := &proactiveDecision{
			state:             model.ProactiveRunNeedUser,
			summary:           summary,
			deliveryKind:      model.ProactiveDeliveryQuestion,
			deliveryTitle:     title,
			deliveryBody:      summary + "\n\n" + question,
			deliveryCardTitle: cardTitle,
			deliveryCardBody:  cardBody,
			question:          question,
			refKey:            &refKey,
		}
		return dec, &tool.Result{Success: true, Data: json.RawMessage(`{"accepted":true}`)}
	case "silent":
		reason := truncateRunesStr(strings.TrimSpace(a.Summary), 1000)
		if reason == "" {
			reason = "silent"
		}
		dec, res := silent("silent")
		dec.summary = reason
		return dec, res
	case "failed":
		errText := truncateRunesStr(strings.TrimSpace(a.Error), 1000)
		if errText == "" {
			return invalid("failed 需要非空 error")
		}
		dec := &proactiveDecision{state: model.ProactiveRunFailed, errCode: "failed", errorText: errText}
		return dec, &tool.Result{Success: true, Data: json.RawMessage(`{"accepted":true}`)}
	case "retry":
		return silent("reflection_no_retry")
	default:
		return invalid(fmt.Sprintf("未知 outcome %q（可选 done/need_user/silent/failed）", outcome))
	}
}
