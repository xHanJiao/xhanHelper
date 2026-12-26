package proactive

import (
	"fmt"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

// ParseProactiveCron 解析标准 5 字段 cron（分 时 日 月 周）。
// 明确拒绝 @daily/@every 等描述符、秒级 6 字段、TZ=/CRON_TZ= 前缀（时区只能走任务 timezone 字段）。
func ParseProactiveCron(expr string) (cron.Schedule, error) {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "" {
		return nil, fmt.Errorf("cron 表达式不能为空")
	}
	upper := strings.ToUpper(trimmed)
	if strings.HasPrefix(upper, "TZ=") || strings.HasPrefix(upper, "CRON_TZ=") {
		return nil, fmt.Errorf("不支持 TZ=/CRON_TZ= 前缀，请用 schedule.timezone 字段指定时区")
	}
	if strings.HasPrefix(trimmed, "@") {
		return nil, fmt.Errorf("不支持 %s 等描述符，请使用标准 5 字段 cron（分 时 日 月 周）", trimmed)
	}
	parser := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)
	sched, err := parser.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("cron 表达式非法（需标准 5 字段：分 时 日 月 周）：%v", err)
	}
	return sched, nil
}

// LoadProactiveLocation 加载 IANA 时区。
func LoadProactiveLocation(tz string) (*time.Location, error) {
	trimmed := strings.TrimSpace(tz)
	if trimmed == "" {
		return nil, fmt.Errorf("timezone 不能为空")
	}
	loc, err := time.LoadLocation(trimmed)
	if err != nil {
		return nil, fmt.Errorf("时区 %q 非法（需 IANA 时区，如 Asia/Shanghai）：%v", trimmed, err)
	}
	return loc, nil
}

// NextProactiveCron 返回 after 之后的下一次触发时刻（UTC），按任务时区计算。
func NextProactiveCron(expr, tz string, after time.Time) (time.Time, error) {
	sched, err := ParseProactiveCron(expr)
	if err != nil {
		return time.Time{}, err
	}
	loc, err := LoadProactiveLocation(tz)
	if err != nil {
		return time.Time{}, err
	}
	next := sched.Next(after.In(loc))
	if next.IsZero() {
		return time.Time{}, fmt.Errorf("cron 表达式 %q 永远不会触发", strings.TrimSpace(expr))
	}
	return next.UTC(), nil
}

// ValidateProactiveCron 校验 cron 合法 + 永不触发 + 任意连续 24h 内触发次数 <= maxPerDay，并预览未来 3 次（UTC）。
func ValidateProactiveCron(expr, tz string, now time.Time, maxPerDay int) ([]time.Time, error) {
	sched, err := ParseProactiveCron(expr)
	if err != nil {
		return nil, err
	}
	loc, err := LoadProactiveLocation(tz)
	if err != nil {
		return nil, err
	}
	if maxPerDay <= 0 {
		maxPerDay = 96
	}
	cursor := now.In(loc)
	count := 0
	var preview []time.Time
	deadline := now.Add(24 * time.Hour)
	for {
		next := sched.Next(cursor)
		if next.IsZero() {
			if count == 0 {
				return nil, fmt.Errorf("cron 表达式 %q 永远不会触发", strings.TrimSpace(expr))
			}
			break
		}
		nextUTC := next.UTC()
		if !nextUTC.After(now.Add(24 * time.Hour)) {
			count++
			if count > maxPerDay {
				return nil, fmt.Errorf("触发过于频繁：未来 24h 内已超过 %d 次（上限 %d），请降低频率", count, maxPerDay)
			}
		}
		if len(preview) < 3 && nextUTC.After(now) {
			preview = append(preview, nextUTC)
		}
		cursor = next
		if cursor.After(deadline.Add(48*time.Hour)) || (len(preview) >= 3 && nextUTC.After(deadline)) {
			break
		}
		if count > maxPerDay {
			break
		}
	}
	if len(preview) == 0 {
		return nil, fmt.Errorf("cron 表达式 %q 在未来没有触发时间", strings.TrimSpace(expr))
	}
	return preview, nil
}

// DescribeProactiveSchedule 生成人话调度摘要（确认条 / list_tasks / overview 共用）。
func DescribeProactiveSchedule(kind, expr, tz string, runAt *time.Time) string {
	loc, err := time.LoadLocation(tz)
	if err != nil || loc == nil {
		loc = time.UTC
	}
	if kind == "once" {
		if runAt == nil {
			return "一次性"
		}
		return fmt.Sprintf("一次性 · %s（%s）", runAt.In(loc).Format("2006-01-02 15:04"), tz)
	}
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return fmt.Sprintf("cron %s（%s）", expr, tz)
	}
	minute, hour, dom, month, dow := fields[0], fields[1], fields[2], fields[3], fields[4]
	if month == "*" && dom == "*" && dow == "*" {
		if hour == "*" && minute == "*" {
			return fmt.Sprintf("每分钟（%s）", tz)
		}
		if hour == "*" && strings.HasPrefix(minute, "*/") {
			return fmt.Sprintf("每 %s 分钟（%s）", strings.TrimPrefix(minute, "*/"), tz)
		}
		if hour == "*" && isPlainNumber(minute) {
			return fmt.Sprintf("每小时 %02s 分（%s）", pad2(minute), tz)
		}
		if isPlainNumber(hour) && isPlainNumber(minute) {
			return fmt.Sprintf("每天 %s:%s（%s）", pad2(hour), pad2(minute), tz)
		}
	}
	if month == "*" && dom == "*" && isPlainNumber(dow) && isPlainNumber(hour) && isPlainNumber(minute) {
		names := []string{"周日", "周日", "周一", "周二", "周三", "周四", "周五", "周六", "周日"}
		idx := 0
		for _, r := range dow {
			if r >= '0' && r <= '9' {
				idx = idx*10 + int(r-'0')
			}
		}
		if idx >= 0 && idx < len(names) {
			return fmt.Sprintf("每%s %s:%s（%s）", names[idx], pad2(hour), pad2(minute), tz)
		}
	}
	return fmt.Sprintf("cron %s（%s）", expr, tz)
}

func isPlainNumber(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func pad2(s string) string {
	if len(s) == 1 {
		return "0" + s
	}
	return s
}

// ProactiveLocalDates 返回 scheduledFor 在任务时区的日历日与前一天（YYYY-MM-DD）。
func ProactiveLocalDates(scheduledFor time.Time, tz string) (localDate, prevLocalDate string) {
	loc, err := time.LoadLocation(tz)
	if err != nil || loc == nil {
		loc = time.UTC
	}
	t := scheduledFor.In(loc)
	localDate = t.Format("2006-01-02")
	prev := time.Date(t.Year(), t.Month(), t.Day(), 12, 0, 0, 0, loc).AddDate(0, 0, -1)
	prevLocalDate = prev.Format("2006-01-02")
	return localDate, prevLocalDate
}

// ProactiveComputeNextScheduled 计算新建/更新/物化后的下一次 occurrence（UTC）。
// once 返回 run_at；cron 从 after 起算。
func ProactiveComputeNextScheduled(kind, expr, tz string, runAt *time.Time, after time.Time) (*time.Time, error) {
	if kind == "once" {
		if runAt == nil {
			return nil, nil
		}
		t := runAt.UTC()
		return &t, nil
	}
	next, err := NextProactiveCron(expr, tz, after)
	if err != nil {
		return nil, err
	}
	return &next, nil
}
