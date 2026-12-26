package agent

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"go.uber.org/zap"

	"xhan-helper/internal/config"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// ProactiveScheduler — 主动任务独立调度器（30s ticker；不与 CronRunner 主循环互相阻塞）。
// scan 顺序固定：物化 → 过期判定 → 晋升客户端任务 → 服务端 claim（仅按空闲槽）→ 孤儿回收 → delivery 过期。
type ProactiveScheduler struct {
	o    *Orchestrator
	repo *service.ProactiveRepo
	cfg  config.ProactiveConfig

	now      func() time.Time
	scanning atomic.Bool

	mu     sync.Mutex
	active map[string]bool
	wg     sync.WaitGroup
}

// NewProactiveScheduler 创建调度器（Orchestrator 必须已注入 ProactiveRepo，nil 直接 panic）。
func NewProactiveScheduler(o *Orchestrator, cfg config.ProactiveConfig) *ProactiveScheduler {
	if o == nil || o.proactiveRepo == nil {
		panic("[proactive] scheduler requires Orchestrator with proactive repo (wiring bug)")
	}
	return &ProactiveScheduler{
		o:      o,
		repo:   o.proactiveRepo,
		cfg:    cfg,
		now:    func() time.Time { return time.Now().UTC() },
		active: make(map[string]bool),
	}
}

// WithSchedulerClock 注入时钟（测试用）。
func (s *ProactiveScheduler) WithSchedulerClock(fn func() time.Time) *ProactiveScheduler {
	if fn != nil {
		s.now = func() time.Time { return fn().UTC() }
	}
	return s
}

func (s *ProactiveScheduler) tickSeconds() int {
	if s.cfg.TickSeconds > 0 {
		return s.cfg.TickSeconds
	}
	return config.ProactiveDefaultTickSeconds
}
func (s *ProactiveScheduler) window() time.Duration {
	h := s.cfg.CatchUpWindowHours
	if h <= 0 {
		h = config.ProactiveDefaultCatchUpWindowHours
	}
	return time.Duration(h) * time.Hour
}
func (s *ProactiveScheduler) scanBatch() int {
	if s.cfg.ScanBatch > 0 {
		return s.cfg.ScanBatch
	}
	return config.ProactiveDefaultScanBatch
}
func (s *ProactiveScheduler) maxConcurrent() int {
	if s.cfg.MaxConcurrentRuns > 0 {
		return s.cfg.MaxConcurrentRuns
	}
	return config.ProactiveDefaultMaxConcurrentRuns
}
func (s *ProactiveScheduler) maxAttempts() int {
	if s.cfg.DefaultMaxAttempts > 0 {
		return s.cfg.DefaultMaxAttempts
	}
	return config.ProactiveDefaultMaxAttempts
}
func (s *ProactiveScheduler) deadline() time.Duration {
	h := s.cfg.DefaultDeadlineHours
	if h <= 0 {
		h = config.ProactiveDefaultDeadlineHours
	}
	return time.Duration(h) * time.Hour
}
func (s *ProactiveScheduler) runTimeout() time.Duration {
	secs := s.cfg.RunTimeoutSeconds
	if secs <= 0 {
		secs = config.ProactiveDefaultRunTimeoutSeconds
	}
	return time.Duration(secs) * time.Second
}

// Start 启动调度 goroutine（先回收上次进程遗留的 running → failed(scheduler_restarted)），阻塞到 ctx 结束。
func (s *ProactiveScheduler) Start(ctx context.Context) {
	s.RecoverOnStartup(ctx)
	s.StartAfterRecovery(ctx)
}

// StartAfterRecovery 启动调度循环（调用方已完成 RecoverOnStartup，避免重复回收），阻塞到 ctx 结束。
func (s *ProactiveScheduler) StartAfterRecovery(ctx context.Context) {
	interval := time.Duration(s.tickSeconds()) * time.Second
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	// 启动后立即扫一轮（补物化/补跑）
	s.TryScan(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.TryScan(ctx)
		}
	}
}

// RecoverOnStartup 进程启动孤儿回收：所有 running → failed(scheduler_restarted)，不自动重试。
func (s *ProactiveScheduler) RecoverOnStartup(ctx context.Context) {
	now := s.now()
	n, err := s.repo.RecoverAllRunning(ctx, now)
	if err != nil {
		logging.L().Error("[proactive] recover orphan running failed", zap.Error(err))
		return
	}
	if n > 0 {
		logging.L().Info("[proactive] recovered orphan running runs as failed", zap.Int("count", n), zap.String("error_code", "scheduler_restarted"))
	}
}

// TryScan 非阻塞扫描：互斥/原子 guard 抢不到直接返回，不阻塞调用方（ticker/CronRunner 语义）。
func (s *ProactiveScheduler) TryScan(ctx context.Context) {
	if !s.scanning.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer s.scanning.Store(false)
		s.scan(ctx)
	}()
}

// RunOnce 同步扫描一轮（测试/排障用）。
func (s *ProactiveScheduler) RunOnce(ctx context.Context) {
	s.scan(ctx)
}

// Wait 等待本调度器启动的服务端 worker 全部结束（测试用）。
func (s *ProactiveScheduler) Wait() { s.wg.Wait() }

func (s *ProactiveScheduler) activeIDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.active))
	for id := range s.active {
		out = append(out, id)
	}
	return out
}

func (s *ProactiveScheduler) activeCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.active)
}

func (s *ProactiveScheduler) scan(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	now := s.now()
	window := s.window()
	batch := s.scanBatch()

	// 1) 物化到期 occurrence（每 task 每轮最多 scanBatch 个，超了下轮续）
	due, err := s.repo.DueTasks(ctx, now, 20)
	if err != nil {
		logging.L().Error("[proactive] scan due tasks failed", zap.Error(err))
	} else {
		for i := range due {
			created, merr := s.repo.MaterializeDueTask(ctx, due[i].ID, now, window, batch, s.maxAttempts())
			if merr != nil {
				if merr == service.ErrProactiveMaterialize {
					logging.L().Info("[proactive] materialize cas retry next scan", zap.String("task_id", shortRunID(due[i].ID)))
				} else {
					logging.L().Error("[proactive] materialize task failed", zap.String("task_id", shortRunID(due[i].ID)), zap.Error(merr))
				}
				continue
			}
			if created > 0 {
				logging.L().Info("[proactive] materialized runs", zap.String("task_id", shortRunID(due[i].ID)), zap.Int("count", created))
			}
		}
	}

	// 2) 过期判定（先于 claim）
	expired, err := s.repo.ExpireRuns(ctx, now, window, batch)
	if err != nil {
		logging.L().Error("[proactive] expire runs failed", zap.Error(err))
	} else if expired > 0 {
		logging.L().Info("[proactive] expired runs", zap.Int("count", expired))
	}

	// 3) 晋升 requires_client 任务 → pending_client
	promoted, err := s.repo.PromoteClientRuns(ctx, now, window, batch)
	if err != nil {
		logging.L().Error("[proactive] promote client runs failed", zap.Error(err))
	} else if promoted > 0 {
		logging.L().Info("[proactive] promoted runs to pending_client", zap.Int("count", promoted))
	}

	// 4) claim 服务端 run（只按空闲槽；worker_conv/pending_client 不占服务端槽）
	freeSlots := s.maxConcurrent() - s.activeCount()
	for i := 0; i < freeSlots; i++ {
		run, cerr := s.repo.ClaimNextServerRun(ctx, now, window, s.deadline())
		if cerr != nil {
			logging.L().Error("[proactive] claim server run failed", zap.Error(cerr))
			break
		}
		if run == nil {
			break
		}
		s.mu.Lock()
		s.active[run.ID] = true
		s.mu.Unlock()
		logging.L().Info("[proactive] claimed server run",
			zap.String("run_id", shortRunID(run.ID)),
			zap.Int("attempt", run.AttemptCount))
		s.wg.Add(1)
		go func(r *model.ProactiveRun) {
			defer s.wg.Done()
			defer func() {
				s.mu.Lock()
				delete(s.active, r.ID)
				s.mu.Unlock()
			}()
			s.runServerAttempt(ctx, r)
		}(run)
	}

	// 5) 孤儿 running 回收（仅超 run_timeout + grace 且不在本进程活跃集合）
	cutoff := now.Add(-(s.runTimeout() + 60*time.Second))
	reclaimed, err := s.repo.ReclaimStaleRunning(ctx, now, cutoff, s.activeIDs())
	if err != nil {
		logging.L().Error("[proactive] reclaim stale running failed", zap.Error(err))
	} else if reclaimed > 0 {
		logging.L().Info("[proactive] reclaimed stale running runs", zap.Int("count", reclaimed))
	}

	// 6) delivery 过期
	if n, derr := s.repo.ExpireDeliveries(ctx, now); derr != nil {
		logging.L().Error("[proactive] expire deliveries failed", zap.Error(derr))
	} else if n > 0 {
		logging.L().Info("[proactive] expired deliveries", zap.Int("count", n))
	}
}

func (s *ProactiveScheduler) runServerAttempt(parent context.Context, run *model.ProactiveRun) {
	ctx, cancel := context.WithTimeout(parent, s.runTimeout())
	defer cancel()
	if err := s.o.RunProactiveWorker(ctx, run, ProactiveAttemptOptions{Now: s.now}); err != nil {
		logging.L().Error("[proactive] server attempt error",
			zap.String("run_id", shortRunID(run.ID)),
			zap.Error(err))
	}
}
