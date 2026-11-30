package activity

import (
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// recomputeMetaKey 记「当前派生层是用哪版规则算出来的」汇总版本键。
const recomputeMetaKey = "recompute_stamp"

// recomputeStartedKey 记「正在重建」的标记，值形如 "<pid>:<RFC3339>"。
// 部署门禁靠它判断现在重启会不会打断重建；带 pid 是为了区分「本进程在跑」与「上次崩溃留下的标记」。
const recomputeStartedKey = "recompute_started_at"

// RecomputeHour 是每日全量重建的墙钟小时（按「一天」的边界时区，默认主机 Local）。
// 全量重建是离线级任务（几百 MB、分钟级 IO），只能放在业务低峰，不能挂在启动路径上。
const RecomputeHour = 3

// RecomputeMaxAge 是派生层被视为新鲜的最长时间，超过即 due。
// 调度器与 -activity-status 共用同一口径，避免两处漂移。
const RecomputeMaxAge = 24 * time.Hour

// recomputeRunningMax 是「正在重建」标记的最长有效时间，超过按崩溃残留处理：
// 避免 pid 被系统复用给别的进程后，部署门禁永久 fail-closed。
// 实测 340MB 重建约 7 分钟，6 小时留足余量。
const recomputeRunningMax = 6 * time.Hour

// RecomputeDue 判断派生数据是否已过期：规则版本变了、距上次成功重算超过 maxAge、从未算过、
// 或时间戳坏掉，都视为过期。启动时只用于记录状态，不再触发重建——重建由墙钟夜间窗口负责
// （频繁重启曾把重建反复打断、IO 打满，见 docs/bugs/079）。
func (s *Store) RecomputeDue(maxAge time.Duration) (bool, error) {
	if s == nil || s.db == nil {
		return false, fmt.Errorf("events.db 未启用")
	}
	stamp, _, err := s.GetMeta(recomputeMetaKey)
	if err != nil {
		return false, fmt.Errorf("read %s: %w", recomputeMetaKey, err)
	}
	if stamp != recomputeStamp() {
		// 版本升级（规则变化）后派生层仍是旧规则产物：标记过期，等下一个墙钟窗口重算。
		return true, nil
	}
	v, ok, err := s.GetMeta("last_recompute_at")
	if err != nil {
		return false, fmt.Errorf("read last_recompute_at: %w", err)
	}
	if !ok || v == "" {
		return true, nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		// 时间戳坏了按过期处理：重算一次会把它覆盖成合法值，比静默跳过安全。
		log.Printf("[activity] last_recompute_at 解析失败（%q），按过期处理: %v", v, err)
		return true, nil
	}
	return time.Since(t) > maxAge, nil
}

// NextRecomputeAt 返回 now 之后最近的一次墙钟重建时刻（每天 RecomputeHour:00）。
// 用墙钟而不是「进程启动 + 24h」：重启不改变节拍，重建永远不会落到启动/部署路径上。
func NextRecomputeAt(now time.Time) time.Time {
	loc := sessionDayLoc
	n := now.In(loc)
	t := time.Date(n.Year(), n.Month(), n.Day(), RecomputeHour, 0, 0, 0, loc)
	if !t.After(n) {
		t = t.AddDate(0, 0, 1)
	}
	return t
}

// RecomputeState 是派生层的一次状态快照，供 -activity-status 与部署门禁使用。
type RecomputeState struct {
	Enabled         bool   `json:"enabled"`
	Running         bool   `json:"running"`
	Due             bool   `json:"due"`
	Stamp           string `json:"stamp"`
	ExpectedStamp   string `json:"expected_stamp"`
	LastRecomputeAt string `json:"last_recompute_at"`
	StartedAt       string `json:"started_at"`
	NextRecomputeAt string `json:"next_recompute_at"`
}

// RecomputeStatus 汇总「是否正在重建 / 是否过期 / 下次窗口」。
// Running 只认活着的进程：重建中崩溃留下的标记不会永久挡住部署。
func (s *Store) RecomputeStatus(maxAge time.Duration) (RecomputeState, error) {
	due, err := s.RecomputeDue(maxAge)
	if err != nil {
		return RecomputeState{}, err
	}
	st := RecomputeState{
		Due:             due,
		ExpectedStamp:   recomputeStamp(),
		NextRecomputeAt: NextRecomputeAt(time.Now()).Format(time.RFC3339),
	}
	if st.Stamp, _, err = s.GetMeta(recomputeMetaKey); err != nil {
		return RecomputeState{}, err
	}
	if st.LastRecomputeAt, _, err = s.GetMeta("last_recompute_at"); err != nil {
		return RecomputeState{}, err
	}
	raw, _, err := s.GetMeta(recomputeStartedKey)
	if err != nil {
		return RecomputeState{}, err
	}
	pid, startedAt, ok := parseRecomputeMarker(raw)
	if ok {
		st.StartedAt = startedAt.UTC().Format(time.RFC3339)
		st.Running = processAlive(pid) && time.Since(startedAt) < recomputeRunningMax
	}
	return st, nil
}

// parseRecomputeMarker 解析 "<pid>:<RFC3339>"。
func parseRecomputeMarker(v string) (pid int, started time.Time, ok bool) {
	rawPID, ts, found := strings.Cut(v, ":")
	if !found {
		return 0, time.Time{}, false
	}
	pid, err := strconv.Atoi(rawPID)
	if err != nil || pid <= 0 {
		return 0, time.Time{}, false
	}
	started, err = time.Parse(time.RFC3339, ts)
	if err != nil {
		return 0, time.Time{}, false
	}
	return pid, started, true
}

// processAlive 用信号 0 探活；EPERM 也代表进程存在（只是没权限发信号）。
func processAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = p.Signal(syscall.Signal(0))
	return err == nil || errors.Is(err, syscall.EPERM)
}

// Recompute 全量重跑所有派生层：区间闭合 → 资源归一 → 五层在场 → 每日分布/体检。
// 每张派生表各自一个写事务（单表内「清空 + 重建」原子；跨表不追求全局一致，读取端按表单表取）。
//
// 重建前先停 ingest（emitter 暂停刷盘），跑完恢复并补刷，避免 emit 写入与重建的写事务撞 busy_timeout。
func (s *Store) Recompute() error {
	if s == nil {
		return fmt.Errorf("events.db 未启用")
	}
	// 写锁独占：挡住 emit 刷盘与客户端上报（二者持读锁），重建期间无人与之撞锁。
	// 顺序：先停 ingest（让 emitter 不再尝试写），再拿写锁（等在途批次结束），最后重建。
	if s.em != nil {
		s.em.pause()
		defer s.em.resume()
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	start := time.Now()
	// 先落「正在重建」标记：部署门禁靠它避免在重建中重启（中断会让下次从头再来）。
	if err := s.SetMeta(recomputeStartedKey, fmt.Sprintf("%d:%s", os.Getpid(), start.UTC().Format(time.RFC3339))); err != nil {
		return fmt.Errorf("write recompute start marker: %w", err)
	}
	defer func() {
		// 标记只用于运维观察；清不掉不影响派生数据正确性，记日志继续。
		if err := s.SetMeta(recomputeStartedKey, ""); err != nil {
			log.Printf("[activity] 清除重算标记失败: %v", err)
		}
	}()
	if err := s.RebuildIntervals(); err != nil {
		return fmt.Errorf("recompute intervals: %w", err)
	}
	if err := s.RebuildResources(); err != nil {
		return fmt.Errorf("recompute resources: %w", err)
	}
	if err := s.RebuildSessions(); err != nil {
		return fmt.Errorf("recompute sessions: %w", err)
	}
	if err := s.RebuildRefs(); err != nil {
		return fmt.Errorf("recompute refs: %w", err)
	}
	if err := s.RebuildDayStats(); err != nil {
		return fmt.Errorf("recompute day stats: %w", err)
	}
	stamp := recomputeStamp()
	now := time.Now().UTC().Format(time.RFC3339)
	if err := s.SetMeta(recomputeMetaKey, stamp); err != nil {
		return fmt.Errorf("write recompute stamp: %w", err)
	}
	// last_recompute_at 记的是「完成时刻」，供调试/监控看节拍是否跑过。
	if err := s.SetMeta("last_recompute_at", now); err != nil {
		return fmt.Errorf("write last_recompute_at: %w", err)
	}
	s.checkpointWAL()
	log.Printf("[activity] 重算完成：stamp=%s 耗时=%s", stamp, time.Since(start).Round(time.Millisecond))
	return nil
}

// recomputeStamp 把派生版本拼成稳定串。
func recomputeStamp() string {
	return "r" + strconv.Itoa(IntervalRuleVersion) +
		"/t" + strconv.Itoa(SessionThresholdVersion) +
		"/n" + strconv.Itoa(NormalizeRuleVersion) +
		"/f" + strconv.Itoa(RefRuleVersion)
}
