package service

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/bytedance/gopkg/util/gopool"
)

const (
	// systemTaskRunnerIdleInterval is the fallback poll interval used to pick up
	// tasks created on other nodes and mark expired leases failed.
	systemTaskRunnerIdleInterval = 15 * time.Second
	systemTaskLockTTL            = 60 * time.Second
	logCleanupBatchSize          = 100

	// systemTaskSchedulerInterval throttles how often the scheduler/stale-lock
	// pass runs, independent of how often the runner wakes to claim tasks.
	systemTaskSchedulerInterval = 15 * time.Second
	systemTaskStaleLockInterval = 30 * time.Second
)

// SystemTaskHandler executes a claimed task of a specific type. Run owns the
// task lifecycle from claim to terminal state: it MUST call
// model.FinishSystemTask (succeeded/failed) before returning and MUST honor
// ctx cancellation, which the runner triggers if the per-type lock is lost.
type SystemTaskHandler interface {
	Type() string
	Run(ctx context.Context, task *model.SystemTask, runnerID string)
}

// ScheduledSystemTaskHandler is a SystemTaskHandler that the scheduler also
// creates periodically when enabled and the configured interval has elapsed
// since the last run.
type ScheduledSystemTaskHandler interface {
	SystemTaskHandler
	Enabled() bool
	Interval() time.Duration
	NewPayload() any
}

var (
	systemTaskHandlersMu sync.RWMutex
	systemTaskHandlers   = map[string]SystemTaskHandler{}
)

// RegisterSystemTaskHandler registers a handler keyed by its Type(). It must be
// called before StartSystemTaskRunner (or any time, since the runner snapshots
// the registry every pass). Re-registering a type replaces the previous handler.
func RegisterSystemTaskHandler(h SystemTaskHandler) {
	if h == nil {
		return
	}
	systemTaskHandlersMu.Lock()
	defer systemTaskHandlersMu.Unlock()
	systemTaskHandlers[h.Type()] = h
}

func registeredSystemTaskHandlers() []SystemTaskHandler {
	systemTaskHandlersMu.RLock()
	defer systemTaskHandlersMu.RUnlock()
	handlers := make([]SystemTaskHandler, 0, len(systemTaskHandlers))
	for _, h := range systemTaskHandlers {
		handlers = append(handlers, h)
	}
	return handlers
}

// logCleanupHandler wraps the existing on-demand log cleanup task as a
// registered (non-scheduled) handler. It is created via StartLogCleanupTask.
type logCleanupHandler struct{}

func (logCleanupHandler) Type() string { return model.SystemTaskTypeLogCleanup }

func (logCleanupHandler) Run(ctx context.Context, task *model.SystemTask, runnerID string) {
	runLogCleanupTask(ctx, task, runnerID)
}

func init() {
	RegisterSystemTaskHandler(logCleanupHandler{})
}

type LogCleanupPayload struct {
	Scope                string `json:"scope,omitempty"`
	TargetTimestamp      int64  `json:"target_timestamp"`
	AuditTargetTimestamp int64  `json:"audit_target_timestamp,omitempty"`
	BatchSize            int    `json:"batch_size"`
}

const (
	LogCleanupScopeUsage = "usage"
	LogCleanupScopeAudit = "audit"
)

var (
	ErrCleanupScope   = errors.New("cleanup.invalid_scope")
	ErrCleanupLogDate = errors.New("cleanup.invalid_log_date")
)

type LogCleanupState struct {
	Total     int64 `json:"total"`
	Processed int64 `json:"processed"`
	Progress  int   `json:"progress"`
	Remaining int64 `json:"remaining"`
}

type LogCleanupResult struct {
	DeletedCount int64 `json:"deleted_count"`
	// AuditDeletedCount 同一次任务里按保留期清理掉的审计日志行数。
	AuditDeletedCount int64 `json:"audit_deleted_count,omitempty"`
}

var (
	systemTaskRunnerOnce sync.Once
	// systemTaskWakeup signals the runner to check for runnable tasks
	// immediately instead of waiting for the idle poll. Buffered so a signal
	// raised while the runner is busy is not lost and is handled on the next loop.
	systemTaskWakeup = make(chan struct{}, 1)
)

// notifySystemTaskRunner wakes the runner without blocking. If a wakeup is
// already pending it is a no-op, which is fine since one pass drains all work.
func notifySystemTaskRunner() {
	select {
	case systemTaskWakeup <- struct{}{}:
	default:
	}
}

func StartSystemTaskRunner() {
	systemTaskRunnerOnce.Do(func() {
		if !common.IsMasterNode {
			return
		}

		runnerID := fmt.Sprintf("%s-%s", common.NodeName, common.GetRandomString(8))
		gopool.Go(func() {
			logger.LogInfo(context.Background(), common.LogText("system task runner started: runner=%s idle_interval=%s", runnerID, systemTaskRunnerIdleInterval))

			ticker := time.NewTicker(systemTaskRunnerIdleInterval)
			defer ticker.Stop()

			var lastScheduler time.Time
			var lastStaleLockCleanup time.Time
			runPass := func() {
				// The scheduler/stale-lock pass is throttled independently of the
				// claim pass: wakeups (e.g. a manual log cleanup) should claim
				// immediately without re-running the scheduler every time.
				now := time.Now()
				if now.Sub(lastStaleLockCleanup) >= systemTaskStaleLockInterval {
					lastStaleLockCleanup = now
					if err := model.ExpireStaleSystemTaskLocks(common.GetTimestamp()); err != nil {
						logger.LogWarn(context.Background(), common.LogText("system task stale lock cleanup failed: %v", err))
					}
				}
				if now.Sub(lastScheduler) >= systemTaskSchedulerInterval {
					lastScheduler = now
					runSystemTaskScheduler()
				}
				runSystemTaskClaimPass(runnerID)
				finishAppliedSyncTasks()
			}

			runPass()
			for {
				select {
				case <-ticker.C:
				case <-systemTaskWakeup:
				}
				runPass()
			}
		})
	})
}

func StartLogCleanupTask(targetTimestamp int64, scope string) (*model.SystemTask, error) {
	if scope != "" && scope != LogCleanupScopeUsage && scope != LogCleanupScopeAudit {
		return nil, ErrCleanupScope
	}
	if scope == LogCleanupScopeAudit {
		if targetTimestamp <= 0 || targetTimestamp > common.GetTimestamp() {
			return nil, ErrCleanupLogDate
		}
		if !operation_setting.GetDataCleanupSetting().Enabled {
			return nil, ErrCleanupDisabled
		}
	}
	if targetTimestamp <= 0 {
		return nil, ErrCleanupDate
	}

	payload := LogCleanupPayload{Scope: scope, TargetTimestamp: targetTimestamp, BatchSize: logCleanupBatchSize}
	if scope == LogCleanupScopeAudit {
		// An older runner ignores scope. Keep its required timestamp invalid so
		// a rolling upgrade can never interpret this as a usage-log deletion.
		payload.TargetTimestamp = 0
		payload.AuditTargetTimestamp = targetTimestamp
		payload.BatchSize = operation_setting.GetDataCleanupSetting().BatchSize
	}

	activeTask, err := model.GetActiveSystemTask(model.SystemTaskTypeLogCleanup)
	if err != nil {
		return nil, err
	}
	if activeTask != nil {
		return reuseLogCleanupTask(activeTask, payload)
	}

	state := LogCleanupState{}
	task, err := model.CreateSystemTask(model.SystemTaskTypeLogCleanup, payload, state)
	if err != nil {
		// Error-log and financial cleanup tasks reserve the same active key.
		// Recheck the reservation after a failed INSERT to cover concurrent starts.
		activeTask, activeErr := model.GetActiveSystemTaskByKey(model.SystemTaskTypeLogCleanup)
		if activeErr == nil && activeTask != nil {
			if activeTask.Type != model.SystemTaskTypeLogCleanup {
				return nil, fmt.Errorf("%w: %v", ErrCleanupBusy, err)
			}
			return reuseLogCleanupTask(activeTask, payload)
		}
		return nil, err
	}
	notifySystemTaskRunner()
	return task, nil
}

func reuseLogCleanupTask(task *model.SystemTask, requested LogCleanupPayload) (*model.SystemTask, error) {
	var active LogCleanupPayload
	if err := task.DecodePayload(&active); err != nil {
		return nil, ErrCleanupBusy
	}
	if active.Scope == "" {
		active.Scope = LogCleanupScopeUsage
	}
	if requested.Scope == "" {
		requested.Scope = LogCleanupScopeUsage
	}
	if active.Scope != requested.Scope || (active.Scope == LogCleanupScopeAudit && active.AuditTargetTimestamp != requested.AuditTargetTimestamp) {
		return nil, ErrCleanupBusy
	}
	return task, nil
}

// EnqueueSystemTask creates an on-demand task of the given type. The returned
// bool is true only when a new pending row was created; false means an active
// task of the same type already exists and was returned.
func EnqueueSystemTask(taskType string, payload any) (*model.SystemTask, bool, error) {
	activeTask, err := model.GetActiveSystemTask(taskType)
	if err != nil {
		return nil, false, err
	}
	if activeTask != nil {
		return activeTask, false, nil
	}

	task, err := model.CreateSystemTask(taskType, payload, nil)
	if err != nil {
		activeTask, activeErr := model.GetActiveSystemTask(taskType)
		if activeErr == nil && activeTask != nil {
			return activeTask, false, nil
		}
		return nil, false, err
	}
	notifySystemTaskRunner()
	return task, true, nil
}

// runSystemTaskClaimPass tries to claim one pending task per registered type
// and dispatches each claimed task in its own goroutine so a long-running
// handler (e.g. channel test) never blocks another type (e.g. log cleanup).
func runSystemTaskClaimPass(runnerID string) {
	handlers := registeredSystemTaskHandlers()
	taskTypes := make([]string, 0, len(handlers))
	for _, handler := range handlers {
		taskTypes = append(taskTypes, handler.Type())
	}
	pendingTasks, err := model.FindEarliestPendingSystemTasks(taskTypes)
	if err != nil {
		logger.LogWarn(context.Background(), common.LogText("system task runner query failed: %v", err))
		return
	}
	for _, handler := range handlers {
		task := pendingTasks[handler.Type()]
		if task == nil {
			continue
		}
		claimedTask, claimed, err := model.ClaimSystemTask(task.ID, handler.Type(), runnerID, systemTaskLockUntil())
		if err != nil {
			logger.LogWarn(context.Background(), common.LogText("system task claim failed: %v", err))
			continue
		}
		if !claimed {
			continue
		}
		dispatchHandler := handler
		dispatchTask := claimedTask
		gopool.Go(func() {
			runWithLeaseHeartbeat(dispatchTask, runnerID, func(ctx context.Context) {
				dispatchHandler.Run(ctx, dispatchTask, runnerID)
			})
		})
	}
}

// runSystemTaskScheduler creates a new task row for each enabled scheduled
// handler whose interval has elapsed since its last run and that has no active
// row. The task active_key unique index deduplicates concurrent creation while
// the per-type lock guarantees only one runner executes the task.
func runSystemTaskScheduler() {
	now := common.GetTimestamp()
	handlers := registeredSystemTaskHandlers()
	scheduledHandlers := make([]ScheduledSystemTaskHandler, 0, len(handlers))
	taskTypes := make([]string, 0, len(handlers))
	for _, handler := range handlers {
		scheduled, ok := handler.(ScheduledSystemTaskHandler)
		if !ok || !scheduled.Enabled() {
			continue
		}
		scheduledHandlers = append(scheduledHandlers, scheduled)
		taskTypes = append(taskTypes, scheduled.Type())
	}
	latestTasks, err := model.GetLatestSystemTasks(taskTypes)
	if err != nil {
		logger.LogWarn(context.Background(), common.LogText("system task scheduler query failed: %v", err))
		return
	}
	for _, scheduled := range scheduledHandlers {
		latest := latestTasks[scheduled.Type()]
		if latest != nil {
			if latest.Status == model.SystemTaskStatusPending || latest.Status == model.SystemTaskStatusRunning {
				continue // an active row already exists
			}
			if now-latest.UpdatedAt < int64(scheduled.Interval().Seconds()) {
				continue // not due yet
			}
		}
		if _, err := model.CreateSystemTask(scheduled.Type(), scheduled.NewPayload(), nil); err != nil {
			activeTask, activeErr := model.GetActiveSystemTask(scheduled.Type())
			if activeErr == nil && activeTask != nil {
				continue
			}
			if activeErr != nil {
				logger.LogWarn(context.Background(), common.LogText("system task scheduler active lookup failed: type=%s err=%v", scheduled.Type(), activeErr))
			}
			logger.LogWarn(context.Background(), common.LogText("system task scheduler create failed: type=%s err=%v", scheduled.Type(), err))
			continue
		}
	}
}

// runWithLeaseHeartbeat renews the per-type lock on a background ticker while
// fn runs. The TTL is a crash-detection window, not a task time limit: an
// arbitrarily long handler stays alive as long as the heartbeat succeeds.
func runWithLeaseHeartbeat(task *model.SystemTask, runnerID string, fn func(ctx context.Context)) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	interval := systemTaskLockTTL / 3
	if interval <= 0 {
		interval = systemTaskLockTTL
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	done := make(chan struct{})

	go func() {
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				if err := model.RenewSystemTaskLock(task.TaskID, runnerID, systemTaskLockUntil()); err != nil {
					cancel()
					return
				}
			}
		}
	}()

	fn(ctx)
	close(done)
}

func runLogCleanupTask(ctx context.Context, task *model.SystemTask, runnerID string) {
	payload := LogCleanupPayload{}
	if err := task.DecodePayload(&payload); err != nil {
		failSystemTask(task, runnerID, err)
		return
	}
	if payload.Scope != "" && payload.Scope != LogCleanupScopeUsage && payload.Scope != LogCleanupScopeAudit {
		failSystemTask(task, runnerID, ErrCleanupScope)
		return
	}
	isAudit := payload.Scope == LogCleanupScopeAudit
	targetTimestamp := payload.TargetTimestamp
	if isAudit {
		targetTimestamp = payload.AuditTargetTimestamp
	}
	if targetTimestamp <= 0 || (isAudit && (payload.TargetTimestamp != 0 || targetTimestamp > common.GetTimestamp())) {
		failSystemTask(task, runnerID, ErrCleanupDate)
		return
	}
	if payload.BatchSize <= 0 {
		payload.BatchSize = logCleanupBatchSize
	}
	countOld := model.CountOldLog
	deleteOld := model.DeleteOldLogBatch
	var batchSleep time.Duration
	if isAudit {
		cfg := operation_setting.GetDataCleanupSetting()
		if !cfg.Enabled {
			failSystemTask(task, runnerID, ErrCleanupDisabled)
			return
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(cfg.TaskTimeoutSec)*time.Second)
		defer cancel()
		db, err := model.OpenAuditLogCleanupDB(ctx)
		if err != nil {
			failSystemTask(task, runnerID, err)
			return
		}
		pool, err := db.DB()
		if err != nil {
			failSystemTask(task, runnerID, err)
			return
		}
		defer pool.Close()
		payload.BatchSize = min(payload.BatchSize, cfg.BatchSize)
		batchSleep = time.Duration(cfg.BatchSleepMS) * time.Millisecond
		queryTimeout := time.Duration(cfg.BatchTimeoutSec) * time.Second
		if db.Dialector.Name() == "clickhouse" {
			// A synchronous mutation can take longer than a relational batch.
			queryTimeout = time.Duration(cfg.TaskTimeoutSec) * time.Second
		}
		countOld = func(ctx context.Context, target int64) (int64, error) {
			ctx, cancel := context.WithTimeout(ctx, queryTimeout)
			defer cancel()
			return model.CountOldAuditLog(ctx, db, target)
		}
		deleteOld = func(ctx context.Context, target int64, limit int) (int64, error) {
			if !operation_setting.GetDataCleanupSetting().Enabled {
				return 0, ErrCleanupDisabled
			}
			ctx, cancel := context.WithTimeout(ctx, queryTimeout)
			defer cancel()
			return model.DeleteOldAuditLogBatch(ctx, db, target, limit)
		}
	}

	state := LogCleanupState{}
	if err := task.DecodeState(&state); err != nil {
		failSystemTask(task, runnerID, err)
		return
	}

	for {
		remaining, err := countOld(ctx, targetTimestamp)
		if err != nil {
			failSystemTask(task, runnerID, err)
			return
		}
		syncLogCleanupStateFromRemaining(&state, remaining)
		if err := model.UpdateSystemTaskState(task.TaskID, runnerID, state); err != nil {
			logSystemTaskLockError(ctx, task, err)
			return
		}
		if state.Remaining == 0 {
			break
		}

		// Track whether this pass deleted anything so a fresh recount that still
		// reports remaining rows resumes immediately instead of waiting for the
		// lock to expire. If a whole pass deletes nothing while rows remain, the
		// rows cannot be removed and we fail instead of busy-looping.
		progressed := false
		for state.Remaining > 0 {
			rowsAffected, err := deleteOld(ctx, targetTimestamp, payload.BatchSize)
			if err != nil {
				failSystemTask(task, runnerID, err)
				return
			}
			if rowsAffected == 0 {
				break
			}
			progressed = true

			state.Processed += rowsAffected
			if state.Total < state.Processed {
				state.Total = state.Processed
			}
			if state.Remaining > rowsAffected {
				state.Remaining -= rowsAffected
			} else {
				state.Remaining = 0
			}
			state.Progress = logCleanupProgress(state.Processed, state.Total)

			if err := model.UpdateSystemTaskState(task.TaskID, runnerID, state); err != nil {
				logSystemTaskLockError(ctx, task, err)
				return
			}
			if batchSleep > 0 {
				timer := time.NewTimer(batchSleep)
				select {
				case <-ctx.Done():
					timer.Stop()
					failSystemTask(task, runnerID, ctx.Err())
					return
				case <-timer.C:
				}
			}
		}

		if !progressed {
			failSystemTask(task, runnerID, errors.New("no log rows were deleted"))
			return
		}
	}

	state.Remaining = 0
	state.Progress = 100
	if state.Total < state.Processed {
		state.Total = state.Processed
	}
	if err := model.UpdateSystemTaskState(task.TaskID, runnerID, state); err != nil {
		logSystemTaskLockError(ctx, task, err)
		return
	}

	// 审计日志按自己的保留期清理，不受本任务的 target_timestamp 影响。
	// 失败只记日志：消费日志已经删干净了，不该因为审计表把任务判失败。
	var auditDeleted int64
	if !isAudit {
		var err error
		auditDeleted, err = runAuditLogCleanup(ctx, payload.BatchSize)
		if err != nil {
			logger.LogWarn(ctx, fmt.Sprintf("audit log cleanup failed: deleted=%d err=%v", auditDeleted, err))
		}
	}
	if err := ctx.Err(); isAudit && err != nil {
		failSystemTask(task, runnerID, err)
		return
	}

	result := LogCleanupResult{DeletedCount: state.Processed, AuditDeletedCount: auditDeleted}
	if err := model.FinishSystemTask(task.TaskID, runnerID, model.SystemTaskStatusSucceeded, result, ""); err != nil {
		logSystemTaskLockError(ctx, task, err)
	}
}

// auditLogCleanupMaxBatches 限定单次任务最多删多少批审计日志。
// 与消费日志清理共用 LOG_DB 连接池，不能让审计表的首次清理（可能积压数百万行）
// 把连接占到任务超时；剩余行数留给下一次清理任务。
const auditLogCleanupMaxBatches = 2000

// runAuditLogCleanup 按 audit_log_setting.retention_days 分批删除过期审计日志。
// 保留期配置为 0 时直接返回。返回已删除行数。
func runAuditLogCleanup(ctx context.Context, batchSize int) (int64, error) {
	target := model.AuditLogCleanupTargetTimestamp()
	if target <= 0 {
		return 0, nil
	}
	if batchSize <= 0 {
		batchSize = logCleanupBatchSize
	}
	var deleted int64
	for range auditLogCleanupMaxBatches {
		if err := ctx.Err(); err != nil {
			return deleted, err
		}
		rows, err := model.DeleteOldAuditLogBatch(ctx, model.LOG_DB, target, batchSize)
		if err != nil {
			return deleted, err
		}
		if rows == 0 {
			return deleted, nil
		}
		deleted += rows
	}
	return deleted, nil
}

func syncLogCleanupStateFromRemaining(state *LogCleanupState, remaining int64) {
	if state.Total <= 0 {
		state.Total = remaining
		state.Processed = 0
	} else {
		processedFromRemaining := state.Total - remaining
		if processedFromRemaining > state.Processed {
			state.Processed = processedFromRemaining
		}
	}
	if state.Processed < 0 {
		state.Processed = 0
	}
	state.Remaining = remaining
	state.Progress = logCleanupProgress(state.Processed, state.Total)
}

func logCleanupProgress(processed int64, total int64) int {
	if total <= 0 {
		return 100
	}
	if processed <= 0 {
		return 0
	}
	if processed >= total {
		return 100
	}
	return int(processed * 100 / total)
}

func systemTaskLockUntil() int64 {
	return common.GetTimestamp() + int64(systemTaskLockTTL.Seconds())
}

// SystemTaskProgress is the state shape used by handlers that report percentage
// progress (channel test, model update). The frontend reads the progress field
// (0-100) to render a per-task progress indicator.
type SystemTaskProgress struct {
	Total     int `json:"total"`
	Processed int `json:"processed"`
	Progress  int `json:"progress"`
}

// NewSystemTaskProgressReporter returns a throttled progress callback bound to a
// running task. Handlers call it with (processed, total) as they iterate work;
// it persists a {processed,total,progress} state at most once every ~2s, always
// emitting the first update and the final 100%.
// Lock-loss errors are ignored: the lease heartbeat cancels the handler ctx on
// loss, so progress writes are best-effort and never abort the run themselves.
// The returned func is single-goroutine only (call it from the handler loop).
func NewSystemTaskProgressReporter(task *model.SystemTask, runnerID string) func(processed, total int) {
	const minWriteInterval = 2 * time.Second
	var (
		lastWriteAt  time.Time
		lastProgress = -1
	)
	return func(processed, total int) {
		progress := 100
		if total > 0 {
			progress = processed * 100 / total
		}
		if progress < 0 {
			progress = 0
		} else if progress > 100 {
			progress = 100
		}

		if progress < 100 {
			if progress == lastProgress {
				return
			}
			if !lastWriteAt.IsZero() && time.Since(lastWriteAt) < minWriteInterval {
				return
			}
		}
		lastProgress = progress
		lastWriteAt = time.Now()

		state := SystemTaskProgress{Total: total, Processed: processed, Progress: progress}
		_ = model.UpdateSystemTaskState(task.TaskID, runnerID, state)
	}
}

func failSystemTask(task *model.SystemTask, runnerID string, err error) {
	logger.LogWarn(context.Background(), common.LogText("system task %s failed: %v", task.TaskID, err))
	message := common.PublicError(err).Error()
	if task.Type == model.SystemTaskTypeLogCleanup {
		message = "cleanup.failed"
	}
	if finishErr := model.FinishSystemTask(task.TaskID, runnerID, model.SystemTaskStatusFailed, nil, message); finishErr != nil {
		logger.LogWarn(context.Background(), common.LogText("system task %s failed to save failure state: %v", task.TaskID, finishErr))
	}
}

func logSystemTaskLockError(ctx context.Context, task *model.SystemTask, err error) {
	if errors.Is(err, model.ErrSystemTaskLockLost) {
		logger.LogWarn(ctx, common.LogText("system task %s lock lost", task.TaskID))
		return
	}
	logger.LogWarn(ctx, common.LogText("system task %s update failed: %v", task.TaskID, err))
}
