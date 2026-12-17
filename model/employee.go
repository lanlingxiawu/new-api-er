package model

import (
	"context"
	"errors"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"golang.org/x/sync/singleflight"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ============================================================================
// EmployeeProfile — 员工档案
// ============================================================================

// EmployeeProfile 记录员工的提成配置。员工本身是普通用户（users 表），
// 通过 user_id 关联；管理员创建此记录后该用户即具备员工身份。
type EmployeeProfile struct {
	Id           int     `json:"id"`
	UserId       int     `json:"user_id" gorm:"uniqueIndex;not null"`
	TargetAmount float64 `json:"target_amount" gorm:"column:target_amount;default:0"` // 业绩目标（USD 金额，0=不设限；业绩=客户消耗额）
	Status       int     `json:"status" gorm:"default:1"`                             // 1=启用 2=禁用
	Remark       string  `json:"remark,omitempty" gorm:"type:varchar(255);default:''"`
	CreatedAt    int64   `json:"created_at" gorm:"autoCreateTime"`
	UpdatedAt    int64   `json:"updated_at" gorm:"autoUpdateTime"`
}

// ============================================================================
// ChannelCostConfig — 渠道成本配置
// ============================================================================

// ChannelCostConfig 记录每个渠道的实际采购成本系数。
// cost_ratio=1.0 表示无折扣（成本 = 标准价格），0.6 表示渠道成本为标准价的 60%。
type ChannelCostConfig struct {
	Id        int     `json:"id"`
	ChannelId int     `json:"channel_id" gorm:"uniqueIndex;not null"`
	CostRatio float64 `json:"cost_ratio" gorm:"not null;default:1"`
	Remark    string  `json:"remark,omitempty" gorm:"type:varchar(255);default:''"`
	Revision  int64   `json:"revision" gorm:"bigint;not null;default:0"`
	CreatedAt int64   `json:"created_at" gorm:"autoCreateTime"`
	UpdatedAt int64   `json:"updated_at" gorm:"autoUpdateTime"`
}

// ============================================================================
// EmployeeCommissionLog — 提成日志
// ============================================================================

// EmployeeCommissionLog 记录每次 API 消费触发的提成计算结果。
// commission_quota 可为负数（退款冲销场景）。
type EmployeeCommissionLog struct {
	Id             int `json:"id" gorm:"index:idx_commission_cleanup_created_id,priority:2"`
	EmployeeId     int `json:"employee_id" gorm:"index;not null"`
	EmployeeUserId int `json:"employee_user_id" gorm:"index;index:idx_employee_commission_created_employee,priority:2;index:idx_employee_commission_created_customer,priority:2;not null"`
	CustomerUserId int `json:"customer_user_id" gorm:"index;index:idx_employee_commission_created_customer,priority:3;not null"`
	// log_id 关联 logs.id，唯一约束用于提成幂等：同一笔消费日志只会产生一条提成记录，
	// 避免上层结算重试导致重复计提。
	LogId           *int    `json:"log_id" gorm:"uniqueIndex"`
	ModelName       string  `json:"model_name" gorm:"type:varchar(255);default:''"`
	ChannelId       int     `json:"channel_id" gorm:"index:idx_employee_commission_created_channel,priority:2;default:0"`
	RevenueQuota    int64   `json:"revenue_quota" gorm:"default:0"`
	CostQuota       int64   `json:"cost_quota" gorm:"default:0"`
	ProfitQuota     int64   `json:"profit_quota" gorm:"default:0"`
	CommissionQuota int64   `json:"commission_quota" gorm:"default:0"`
	CommissionRate  float64 `json:"commission_rate" gorm:"default:0"`
	CostRatio       float64 `json:"cost_ratio"`
	GroupRatio      float64 `json:"group_ratio"`
	// settle_status: 0=待结算 1=已结算 2=已撤销（v2 实现结算功能）
	SettleStatus int   `json:"settle_status" gorm:"default:0"`
	SettledAt    int64 `json:"settled_at" gorm:"default:0"`
	CreatedAt    int64 `json:"created_at" gorm:"autoCreateTime;index;index:idx_employee_commission_created_employee,priority:1;index:idx_employee_commission_created_channel,priority:1;index:idx_employee_commission_created_customer,priority:1;index:idx_commission_cleanup_created_id,priority:1"`
}

// employeeCommissionLogIdIndex 是 LogId 字段 uniqueIndex 标签生成的索引名。
const employeeCommissionLogIdIndex = "idx_employee_commission_logs_log_id"

// migrateEmployeeCommissionLogIdUniqueIndex 在 AutoMigrate 之前把 log_id 上遗留的
// 普通索引删掉，让 AutoMigrate 以唯一索引重建。
//
// 动因：该字段最初是普通 index，后改为 uniqueIndex（提成幂等）。旧库里同名索引仍是
// 非唯一的；gorm.io/driver/mysql v1.5+ 的 MigrateColumnUnique 发现列非唯一且字段带
// UniqueIndex 时，会不检查同名索引直接 CREATE UNIQUE INDEX，报
// "Duplicate key name 'idx_employee_commission_logs_log_id'" 并中断整个启动迁移。
// 仅 MySQL 走这条驱动路径；PostgreSQL/SQLite 的通用 Migrator 不受影响。
// 若历史数据里已有重复 log_id，重建唯一索引会失败并阻断启动，需要先人工清理重复行。
func migrateEmployeeCommissionLogIdUniqueIndex(db *gorm.DB) error {
	if db == nil || !common.UsingMainDatabase(common.DatabaseTypeMySQL) {
		return nil
	}
	migrator := db.Migrator()
	if !migrator.HasTable(&EmployeeCommissionLog{}) {
		return nil
	}
	indexes, err := migrator.GetIndexes(&EmployeeCommissionLog{})
	if err != nil {
		return err
	}
	for _, index := range indexes {
		if index.Name() != employeeCommissionLogIdIndex {
			continue
		}
		if unique, ok := index.Unique(); ok && !unique {
			common.SysLog("dropping legacy non-unique index " + employeeCommissionLogIdIndex + " so it can be rebuilt as unique")
			return migrator.DropIndex(&EmployeeCommissionLog{}, employeeCommissionLogIdIndex)
		}
		return nil
	}
	return nil
}

// ============================================================================
// 缓存：渠道成本系数（避免每次结算都查数据库）
// ============================================================================

// 渠道成本系数缓存：L1 进程内按 channelId 缓存（带抖动 TTL）→ 集群下 Redis 共享 → DB。
//   - L1 命中为纳秒级 map 读，避免每次结算都打 Redis/DB；仅 L1 过期时才回源。
//   - TTL 与抖动来自 ledger_pipeline_setting，写操作通过 RedisDel + L1 Delete 精确失效。
const channelCostDefaultRatio = 1.0

type channelCostMemEntry struct {
	ratio     float64
	expiresAt time.Time
}

var channelCostMem sync.Map // channelId -> channelCostMemEntry

// channelCostSF coalesces concurrent cold misses on the same channel into one L2/DB
// load, so a burst of settlements right after the L1/Redis TTL expires does not stampede.
var channelCostSF singleflight.Group

func channelCostRedisKey(channelId int) string {
	return "channel_cost_ratio:" + strconv.Itoa(channelId)
}

func channelCostTTL() time.Duration {
	return operation_setting.GetLedgerPipelineSetting().GetJitteredCacheTTL(operation_setting.CacheIdxChannelCostRatio)
}

// ResetChannelCostCache 清空渠道成本系数 L1 内存缓存。
func ResetChannelCostCache() {
	channelCostMem.Range(func(k, _ any) bool {
		channelCostMem.Delete(k)
		return true
	})
}

// invalidateChannelCostCache 失效指定渠道的成本系数缓存。
// 集群下删除对应 Redis 键触发全局失效；同时删除 L1 内存条目。
func invalidateChannelCostCache(channelId int) {
	if common.RedisEnabled {
		_ = common.RedisDelKey(channelCostRedisKey(channelId))
	}
	channelCostMem.Delete(channelId)
}

func commitChannelCostCacheInvalidation(channelId int) {
	invalidateChannelCostCache(channelId)
	BumpSyncTopic(SyncTopicChannelCosts)
	if common.RedisEnabled {
		time.AfterFunc(time.Second, func() {
			defer func() {
				if recovered := recover(); recovered != nil {
					common.SysError("panic during delayed channel cost cache invalidation")
				}
			}()
			_ = common.RedisDelKey(channelCostRedisKey(channelId))
		})
	}
}

// loadChannelCostRatioFromDB 从数据库读取成本系数，未配置返回默认值 1.0。
func loadChannelCostRatioFromDB(channelId int) float64 {
	var cfg ChannelCostConfig
	if err := DB.Where("channel_id = ?", channelId).First(&cfg).Error; err != nil {
		return channelCostDefaultRatio
	}
	return cfg.CostRatio
}

// GetChannelCostRatio 返回渠道成本系数，未配置时返回 1.0（标准成本）。
// L1 内存 → (集群)Redis → DB；每层写入用带抖动的 TTL，避免缓存同时过期踩踏；
// L2/DB 回源经 single-flight 合并，过期瞬间并发结算只打一次库。
func GetChannelCostRatio(channelId int) float64 {
	if v, ok := channelCostMem.Load(channelId); ok {
		e := v.(channelCostMemEntry)
		if time.Now().Before(e.expiresAt) {
			return e.ratio
		}
	}
	v, _, _ := channelCostSF.Do(strconv.Itoa(channelId), func() (interface{}, error) {
		// 再查一次 L1：可能已被并发的同 key 请求填充。
		if v, ok := channelCostMem.Load(channelId); ok {
			e := v.(channelCostMemEntry)
			if time.Now().Before(e.expiresAt) {
				return e.ratio, nil
			}
		}
		var ratio float64
		if common.RedisEnabled {
			key := channelCostRedisKey(channelId)
			if val, err := common.RedisGet(key); err == nil {
				if r, perr := strconv.ParseFloat(val, 64); perr == nil {
					ratio = r
				} else {
					ratio = loadChannelCostRatioFromDB(channelId)
					_ = common.RedisSet(key, strconv.FormatFloat(ratio, 'f', -1, 64), channelCostTTL())
				}
			} else {
				ratio = loadChannelCostRatioFromDB(channelId)
				_ = common.RedisSet(key, strconv.FormatFloat(ratio, 'f', -1, 64), channelCostTTL())
			}
		} else {
			ratio = loadChannelCostRatioFromDB(channelId)
		}
		channelCostMem.Store(channelId, channelCostMemEntry{ratio: ratio, expiresAt: time.Now().Add(channelCostTTL())})
		return ratio, nil
	})
	return v.(float64)
}

// ============================================================================
// EmployeeProfile CRUD
// ============================================================================

// GetEmployeeById 根据 employee.id 查询员工档案（不限状态）。
func GetEmployeeById(id int) (*EmployeeProfile, error) {
	var emp EmployeeProfile
	err := DB.Where("id = ?", id).First(&emp).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	return &emp, err
}

// employeeByUserIdCache 缓存 userId → *EmployeeProfile（启用状态）。
// 非员工缓存 nil 值，避免对非员工用户重复查库。
// 员工创建/更新/禁用时调用 InvalidateEmployeeCache 失效。
var (
	employeeByUserIdCache     = make(map[int]*employeeCacheEntry)
	employeeByUserIdCacheLock sync.RWMutex
)

type employeeCacheEntry struct {
	profile   *EmployeeProfile // nil 表示非员工
	expiresAt time.Time
}

// GetEmployeeByUserId 根据 user_id 查询启用的员工档案，未找到返回 nil。
func GetEmployeeByUserId(userId int) *EmployeeProfile {
	profile, _ := GetEmployeeByUserIdWithContext(context.Background(), userId)
	return profile
}

func GetEmployeeByUserIdWithContext(ctx context.Context, userId int) (*EmployeeProfile, error) {
	employeeByUserIdCacheLock.RLock()
	if entry, ok := employeeByUserIdCache[userId]; ok && time.Now().Before(entry.expiresAt) {
		employeeByUserIdCacheLock.RUnlock()
		return entry.profile, nil
	}
	employeeByUserIdCacheLock.RUnlock()

	var emp EmployeeProfile
	err := DB.WithContext(ctx).Where("user_id = ? AND status = 1", userId).First(&emp).Error
	var profile *EmployeeProfile
	if err == nil {
		profile = &emp
	} else if err != gorm.ErrRecordNotFound {
		return nil, err
	}

	employeeByUserIdCacheLock.Lock()
	employeeByUserIdCache[userId] = &employeeCacheEntry{profile: profile, expiresAt: time.Now().Add(operation_setting.GetLedgerPipelineSetting().GetJitteredCacheTTL(operation_setting.CacheIdxEmployeeProfile))}
	employeeByUserIdCacheLock.Unlock()

	return profile, nil
}

// InvalidateEmployeeCache 清除指定用户的员工缓存。在创建/更新/禁用员工后调用。
func InvalidateEmployeeCache(userId int) {
	employeeByUserIdCacheLock.Lock()
	delete(employeeByUserIdCache, userId)
	employeeByUserIdCacheLock.Unlock()
}

// IsEmployee 判断指定用户是否是启用状态的员工。
func IsEmployee(userId int) bool {
	return GetEmployeeByUserId(userId) != nil
}

// HasEmployeeProfile reports whether a user already has any employee profile.
func HasEmployeeProfile(userId int) bool {
	var count int64
	err := DB.Model(&EmployeeProfile{}).Where("user_id = ?", userId).Count(&count).Error
	if err != nil {
		common.SysLog("failed to check employee profile: user_id=" + strconv.Itoa(userId) + ", error=" + err.Error())
		return false
	}
	return count > 0
}

func GetEmployeeProfileStatusesByUserIds(userIds []int) (map[int]int, error) {
	statuses := make(map[int]int, len(userIds))
	if len(userIds) == 0 {
		return statuses, nil
	}
	type statusRow struct {
		UserId int
		Status int
	}
	var rows []statusRow
	if err := DB.Model(&EmployeeProfile{}).
		Select("user_id, status").
		Where("user_id IN ?", userIds).
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		statuses[row.UserId] = row.Status
	}
	return statuses, nil
}

type EmployeeFilter struct {
	UserId        int
	Keyword       string
	Status        int
	SortBy        string
	SortOrder     string
	PeriodStartAt int64
}

// GetAllEmployees 获取员工列表（分页）。
func GetAllEmployees(page, pageSize int, filter EmployeeFilter) ([]*EmployeeProfile, int64, error) {
	var employees []*EmployeeProfile
	var total int64

	offset := (page - 1) * pageSize
	tx := DB.Model(&EmployeeProfile{})
	if filter.UserId != 0 {
		tx = tx.Where("employee_profiles.user_id = ?", filter.UserId)
	}
	if filter.Status != 0 {
		tx = tx.Where("employee_profiles.status = ?", filter.Status)
	}
	if filter.Keyword != "" {
		keyword := "%" + filter.Keyword + "%"
		tx = tx.Joins("LEFT JOIN users ON users.id = employee_profiles.user_id").
			Where("users.username LIKE ? OR users.display_name LIKE ? OR users.email LIKE ? OR users.remark LIKE ?", keyword, keyword, keyword, keyword)
	}
	if err := tx.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	periodStartAt := filter.PeriodStartAt
	if periodStartAt == 0 {
		periodStartAt = ResolveCommissionMonthlyPeriod(time.Now().Unix()).PeriodStartAt
	}
	orderColumn := "employee_profiles.id"
	switch filter.SortBy {
	case "id":
		orderColumn = "employee_profiles.id"
	case "user_id":
		orderColumn = "employee_profiles.user_id"
	case "username":
		tx = tx.Joins("LEFT JOIN users AS sort_users ON sort_users.id = employee_profiles.user_id")
		orderColumn = "sort_users.username"
	case "target_amount":
		orderColumn = "employee_profiles.target_amount"
	case "customer_count":
		tx = tx.Joins("LEFT JOIN (SELECT inviter_id AS employee_user_id, COUNT(*) AS customer_count FROM users WHERE role = ? GROUP BY inviter_id) customer_rollup ON customer_rollup.employee_user_id = employee_profiles.user_id", common.RoleCommonUser)
		orderColumn = "COALESCE(customer_rollup.customer_count, 0)"
	case "total_consumption_quota":
		tx = tx.Joins("LEFT JOIN (SELECT inviter_id AS employee_user_id, COALESCE(SUM(used_quota),0) AS total_consumption_quota FROM users WHERE role = ? GROUP BY inviter_id) consumption_rollup ON consumption_rollup.employee_user_id = employee_profiles.user_id", common.RoleCommonUser)
		orderColumn = "COALESCE(consumption_rollup.total_consumption_quota, 0)"
	case "total_cost_quota":
		tx = tx.Joins("LEFT JOIN (SELECT employee_user_id, COALESCE(SUM(cost_quota),0) AS total_cost_quota FROM employee_commission_daily_stats GROUP BY employee_user_id) commission_rollup ON commission_rollup.employee_user_id = employee_profiles.user_id")
		orderColumn = "COALESCE(commission_rollup.total_cost_quota, 0)"
	case "total_profit_quota":
		tx = tx.Joins("LEFT JOIN (SELECT employee_user_id, COALESCE(SUM(profit_quota),0) AS total_profit_quota FROM employee_commission_daily_stats GROUP BY employee_user_id) commission_rollup ON commission_rollup.employee_user_id = employee_profiles.user_id")
		orderColumn = "COALESCE(commission_rollup.total_profit_quota, 0)"
	case "total_commission_quota":
		tx = tx.Joins("LEFT JOIN (SELECT employee_user_id, COALESCE(SUM(commission_quota),0) AS total_commission_quota FROM employee_commission_daily_stats GROUP BY employee_user_id) commission_rollup ON commission_rollup.employee_user_id = employee_profiles.user_id")
		orderColumn = "COALESCE(commission_rollup.total_commission_quota, 0)"
	case "period_consumption_quota":
		// 本期消费 = 当前 reset 周期内的 revenue_quota 汇总（与列表展示口径一致）
		tx = tx.Joins("LEFT JOIN (SELECT d.employee_user_id, COALESCE(SUM(d.revenue_quota),0) AS period_consumption_quota FROM employee_commission_reset_period_daily_stats d LEFT JOIN employee_tier_levels l ON l.user_id = d.employee_user_id AND d.reset_started_at = COALESCE(NULLIF(l.baseline_reset_at,0),?) GROUP BY d.employee_user_id) period_consumption_rollup ON period_consumption_rollup.employee_user_id = employee_profiles.user_id", periodStartAt)
		orderColumn = "COALESCE(period_consumption_rollup.period_consumption_quota, 0)"
	case "period_cost_quota":
		// 本期成本 = 当前 reset 周期内的 cost_quota 汇总（与列表展示口径一致）
		tx = tx.Joins("LEFT JOIN (SELECT d.employee_user_id, COALESCE(SUM(d.cost_quota),0) AS period_cost_quota FROM employee_commission_reset_period_daily_stats d LEFT JOIN employee_tier_levels l ON l.user_id = d.employee_user_id AND d.reset_started_at = COALESCE(NULLIF(l.baseline_reset_at,0),?) GROUP BY d.employee_user_id) period_cost_rollup ON period_cost_rollup.employee_user_id = employee_profiles.user_id", periodStartAt)
		orderColumn = "COALESCE(period_cost_rollup.period_cost_quota, 0)"
	case "period_profit_quota":
		// 本期利润 = 当前 reset 周期内的 profit_quota 汇总（与列表展示口径一致）
		tx = tx.Joins("LEFT JOIN (SELECT d.employee_user_id, COALESCE(SUM(d.profit_quota),0) AS period_profit_quota FROM employee_commission_reset_period_daily_stats d LEFT JOIN employee_tier_levels l ON l.user_id = d.employee_user_id AND d.reset_started_at = COALESCE(NULLIF(l.baseline_reset_at,0),?) GROUP BY d.employee_user_id) period_profit_rollup ON period_profit_rollup.employee_user_id = employee_profiles.user_id", periodStartAt)
		orderColumn = "COALESCE(period_profit_rollup.period_profit_quota, 0)"
	case "period_commission_quota":
		// 本期提成 = 当前 reset 周期内 SUM(profit_quota) × 当前等级利率。
		// 提成模型为阶梯制全量覆盖：升级后所有本期业绩统一按当前比例重算，
		// 因此不能累加逐笔 commission_quota，须用 profit × rate 计算。
		tx = tx.Joins("LEFT JOIN (SELECT d.employee_user_id, COALESCE(SUM(d.profit_quota),0) * COALESCE(t2.rate,0) AS period_commission_quota FROM employee_commission_reset_period_daily_stats d LEFT JOIN employee_tier_levels l ON l.user_id = d.employee_user_id AND d.reset_started_at = COALESCE(NULLIF(l.baseline_reset_at,0),?) LEFT JOIN employee_commission_tiers t2 ON t2.id = l.tier_id GROUP BY d.employee_user_id, t2.rate) period_commission_rollup ON period_commission_rollup.employee_user_id = employee_profiles.user_id", periodStartAt)
		orderColumn = "COALESCE(period_commission_rollup.period_commission_quota, 0)"
	case "current_performance_quota":
		// 当前业绩 = 当前 reset 周期内的 profit_quota 汇总（与列表展示口径一致）
		tx = tx.Joins("LEFT JOIN (SELECT d.employee_user_id, COALESCE(SUM(d.profit_quota),0) AS current_profit_quota FROM employee_commission_reset_period_daily_stats d LEFT JOIN employee_tier_levels l ON l.user_id = d.employee_user_id AND d.reset_started_at = COALESCE(NULLIF(l.baseline_reset_at,0),?) GROUP BY d.employee_user_id) current_perf_rollup ON current_perf_rollup.employee_user_id = employee_profiles.user_id", periodStartAt)
		orderColumn = "COALESCE(current_perf_rollup.current_profit_quota, 0)"
	case "current_commission_quota":
		// 当前提成 = 当前 reset 周期内 SUM(profit_quota) × 当前等级利率。
		// 提成模型为阶梯制全量覆盖：升级后所有本期业绩统一按当前比例重算，
		// 因此不能累加逐笔 commission_quota，须用 profit × rate 计算。
		tx = tx.Joins("LEFT JOIN (SELECT d.employee_user_id, COALESCE(SUM(d.profit_quota),0) * COALESCE(t2.rate,0) AS current_commission_quota FROM employee_commission_reset_period_daily_stats d LEFT JOIN employee_tier_levels l ON l.user_id = d.employee_user_id AND d.reset_started_at = COALESCE(NULLIF(l.baseline_reset_at,0),?) LEFT JOIN employee_commission_tiers t2 ON t2.id = l.tier_id GROUP BY d.employee_user_id, t2.rate) current_commission_rollup ON current_commission_rollup.employee_user_id = employee_profiles.user_id", periodStartAt)
		orderColumn = "COALESCE(current_commission_rollup.current_commission_quota, 0)"
	case "current_tier_rate":
		tx = tx.Joins("LEFT JOIN employee_tier_levels AS tier_levels_sort ON tier_levels_sort.user_id = employee_profiles.user_id").
			Joins("LEFT JOIN employee_commission_tiers AS tiers_sort ON tiers_sort.id = tier_levels_sort.tier_id")
		orderColumn = "COALESCE(tiers_sort.rate, 0)"
	case "current_tier_level":
		tx = tx.Joins("LEFT JOIN employee_tier_levels AS tier_levels_sort ON tier_levels_sort.user_id = employee_profiles.user_id").
			Joins("LEFT JOIN employee_commission_tiers AS tiers_sort ON tiers_sort.id = tier_levels_sort.tier_id")
		orderColumn = "COALESCE(tiers_sort.level, 0)"
	case "status":
		orderColumn = "employee_profiles.status"
	case "remark":
		tx = tx.Joins("LEFT JOIN users AS remark_users ON remark_users.id = employee_profiles.user_id")
		orderColumn = "remark_users.remark"
	case "created_at":
		orderColumn = "employee_profiles.created_at"
	}
	orderDirection := "DESC"
	if strings.EqualFold(filter.SortOrder, "asc") {
		orderDirection = "ASC"
	}
	// 禁用员工（status=2）始终排在最后；显式按状态排序时尊重用户选择。
	// CASE WHEN 返回整数 0/1，SQLite/MySQL/PostgreSQL 通用。
	if filter.SortBy != "status" {
		tx = tx.Order("CASE WHEN employee_profiles.status = 2 THEN 1 ELSE 0 END ASC")
	}
	if err := tx.Order(orderColumn + " " + orderDirection).Offset(offset).Limit(pageSize).Find(&employees).Error; err != nil {
		return nil, 0, err
	}
	return employees, total, nil
}

// CreateEmployee 创建员工档案，并确保对应的 user_extensions 记录存在。
func CreateEmployee(emp *EmployeeProfile) error {
	if err := DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(emp).Error; err != nil {
			return err
		}
		if err := tx.Model(&User{}).
			Where("id = ?", emp.UserId).
			Updates(map[string]interface{}{
				"inviter_id": 0,
				"remark":     emp.Remark,
			}).Error; err != nil {
			return err
		}
		return tx.Delete(&CustomerProfile{}, "customer_user_id = ?", emp.UserId).Error
	}); err != nil {
		return err
	}
	InvalidateEmployeeCache(emp.UserId)
	InvalidateInviterIdCache(emp.UserId)
	return EnsureUserExtension(emp.UserId)
}

// UpdateEmployee 更新员工档案。记录不存在时返回 gorm.ErrRecordNotFound。
// 先做存在性校验（避免 MySQL 在值未变化时 RowsAffected=0 被误判为不存在）。
func UpdateEmployee(emp *EmployeeProfile) error {
	var existing EmployeeProfile
	if err := DB.Select("id", "user_id").Where("id = ?", emp.Id).First(&existing).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			return gorm.ErrRecordNotFound
		}
		return err
	}
	err := DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&EmployeeProfile{}).Where("id = ?", emp.Id).Updates(map[string]interface{}{
			"status": emp.Status,
			"remark": emp.Remark,
		}).Error; err != nil {
			return err
		}
		return tx.Model(&User{}).Where("id = ?", existing.UserId).Update("remark", emp.Remark).Error
	})
	if err == nil {
		InvalidateEmployeeCache(existing.UserId)
		_ = invalidateUserCache(existing.UserId)
	}
	return err
}

// DisableEmployee 禁用员工（软删除）。
func DisableEmployee(id int) error {
	// 先查 userId 用于失效缓存
	emp, _ := GetEmployeeById(id)
	err := DB.Model(&EmployeeProfile{}).Where("id = ?", id).
		Update("status", 2).Error
	if err == nil && emp != nil {
		InvalidateEmployeeCache(emp.UserId)
	}
	return err
}

// ============================================================================
// ChannelCostConfig CRUD
// ============================================================================

const MaxChannelCostRatio = 100

var ErrChannelCostRevisionConflict = errors.New("channel cost revision conflict")
var ErrChannelCostRatioInvalid = errors.New("channel cost ratio must be between 0 and 100")

func validateChannelCostRatio(costRatio float64) error {
	if math.IsNaN(costRatio) || math.IsInf(costRatio, 0) || costRatio < 0 || costRatio > MaxChannelCostRatio {
		return ErrChannelCostRatioInvalid
	}
	return nil
}

func GetChannelCostConfig(channelId int) (ChannelCostConfig, error) {
	config := ChannelCostConfig{ChannelId: channelId, CostRatio: channelCostDefaultRatio}
	err := DB.Where("channel_id = ?", channelId).Take(&config).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return config, nil
	}
	return config, err
}

// UpsertChannelCostConfig 创建或更新渠道成本配置，并将已配置的监控置为人工固化。
func UpsertChannelCostConfig(channelId int, costRatio float64, remark string, audit ...*AuditChanges) error {
	err := DB.Transaction(func(tx *gorm.DB) error {
		return upsertChannelCostConfig(tx, channelId, costRatio, remark, audit...)
	})
	if err != nil {
		return err
	}
	commitChannelCostCacheInvalidation(channelId)
	return nil
}

func UpdateChannelCostConfig(channelId int, costRatio float64, expectedRevision int64, preserveRemark bool, audit ...*AuditChanges) error {
	err := DB.Transaction(func(tx *gorm.DB) error {
		return writeChannelCostConfig(tx, channelId, costRatio, "", &expectedRevision, preserveRemark, true, audit...)
	})
	if err != nil {
		return err
	}
	commitChannelCostCacheInvalidation(channelId)
	return nil
}

func upsertChannelCostConfig(tx *gorm.DB, channelId int, costRatio float64, remark string, audit ...*AuditChanges) error {
	return writeChannelCostConfig(tx, channelId, costRatio, remark, nil, false, true, audit...)
}

func writeChannelCostConfig(tx *gorm.DB, channelId int, costRatio float64, remark string, expectedRevision *int64, preserveRemark, lockMonitor bool, audit ...*AuditChanges) error {
	if err := validateChannelCostRatio(costRatio); err != nil {
		return err
	}
	var cfg ChannelCostConfig
	err := tx.Where("channel_id = ?", channelId).First(&cfg).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		if expectedRevision != nil && *expectedRevision != 0 {
			return ErrChannelCostRevisionConflict
		}
		now := time.Now().Unix()
		err = tx.Model(&ChannelCostConfig{}).Create(map[string]any{
			"channel_id": channelId,
			"cost_ratio": costRatio,
			"remark":     remark,
			"revision":   0,
			"created_at": now,
			"updated_at": now,
		}).Error
		if err != nil {
			return err
		}
		if lockMonitor {
			if err := lockChannelCostMonitorTx(tx, channelId); err != nil {
				return err
			}
		}
		if optionalAudit(audit) != nil {
			audit[0].Add(AuditTarget("channel", channelId, ""), AuditFields{}, AuditFields{"cost_ratio": costRatio, "remark": remark})
		}
		return nil
	}
	if err != nil {
		return err
	}
	if expectedRevision != nil && *expectedRevision != cfg.Revision {
		return ErrChannelCostRevisionConflict
	}
	if preserveRemark {
		remark = cfg.Remark
	}
	before := AuditFields{"cost_ratio": cfg.CostRatio, "remark": cfg.Remark}
	result := tx.Model(&ChannelCostConfig{}).
		Where("id = ? AND revision = ?", cfg.Id, cfg.Revision).
		Updates(map[string]any{
			"cost_ratio": costRatio,
			"remark":     remark,
			"revision":   gorm.Expr("revision + 1"),
			"updated_at": time.Now().Unix(),
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return ErrChannelCostRevisionConflict
	}
	if lockMonitor {
		if err := lockChannelCostMonitorTx(tx, channelId); err != nil {
			return err
		}
	}
	if optionalAudit(audit) != nil {
		audit[0].Add(AuditTarget("channel", channelId, ""), before, AuditFields{"cost_ratio": costRatio, "remark": remark})
	}
	return nil
}

// DeleteChannelCostConfig 删除渠道成本配置（恢复默认 1.0）。
func DeleteChannelCostConfig(channelId int, audit ...*AuditChanges) error {
	var before AuditFields
	err := DB.Transaction(func(tx *gorm.DB) error {
		var cfg ChannelCostConfig
		err := tx.Where("channel_id = ?", channelId).Take(&cfg).Error
		if err == nil {
			before = AuditFields{"cost_ratio": cfg.CostRatio, "remark": cfg.Remark}
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err := tx.Where("channel_id = ?", channelId).Delete(&ChannelCostConfig{}).Error; err != nil {
			return err
		}
		return lockChannelCostMonitorTx(tx, channelId)
	})
	if err != nil {
		return err
	}
	commitChannelCostCacheInvalidation(channelId)
	if before != nil && optionalAudit(audit) != nil {
		audit[0].Add(AuditTarget("channel", channelId, ""), before, AuditFields{})
	}
	return nil
}

// GetAllChannelCostConfigs 获取所有渠道成本配置。
func GetAllChannelCostConfigs() ([]*ChannelCostConfig, error) {
	var configs []*ChannelCostConfig
	err := DB.Order("channel_id ASC").Find(&configs).Error
	return configs, err
}

// ============================================================================
// EmployeeCommissionLog 查询
// ============================================================================

type CommissionLogFilter struct {
	EmployeeUserId int
	CustomerUserId int
	ModelName      string
	ChannelId      int
	LossStatus     string
	StartTime      int64
	EndTime        int64
	Page           int
	PageSize       int
}

func applyCommissionLogFilter(tx *gorm.DB, filter CommissionLogFilter) *gorm.DB {
	if filter.EmployeeUserId != 0 {
		tx = tx.Where("employee_user_id = ?", filter.EmployeeUserId)
	}
	if filter.CustomerUserId != 0 {
		tx = tx.Where("customer_user_id = ?", filter.CustomerUserId)
	}
	if filter.ModelName != "" {
		tx = tx.Where("model_name LIKE ?", "%"+filter.ModelName+"%")
	}
	if filter.ChannelId != 0 {
		tx = tx.Where("channel_id = ?", filter.ChannelId)
	}
	switch strings.TrimSpace(filter.LossStatus) {
	case "loss":
		tx = tx.Where("profit_quota < ?", 0)
	case "normal":
		tx = tx.Where("profit_quota >= ?", 0)
	}
	return applyCreatedAtTimeRange(tx, filter.StartTime, filter.EndTime)
}

func canCountCommissionLogsFromDaily(filter CommissionLogFilter) bool {
	return filter.CustomerUserId == 0 &&
		filter.ChannelId == 0 &&
		strings.TrimSpace(filter.LossStatus) == "" &&
		strings.TrimSpace(filter.ModelName) == ""
}

func countCommissionLogsFromDailyRange(startDate, endDate int64, employeeUserId int) (int64, error) {
	var total int64
	tx := DB.Model(&EmployeeCommissionDailyStat{}).
		Select("COALESCE(SUM(record_count), 0)").
		Where("stat_date >= ? AND stat_date <= ?", startDate, endDate)
	if employeeUserId != 0 {
		tx = tx.Where("employee_user_id = ?", employeeUserId)
	}
	err := tx.Scan(&total).Error
	return total, err
}

func countCommissionLogsFromLedgerRange(filter CommissionLogFilter, startTime, endTime int64) (int64, error) {
	var total int64
	filter.StartTime = startTime
	filter.EndTime = endTime
	tx := applyCommissionLogFilter(DB.Model(&EmployeeCommissionLog{}), filter)
	err := tx.Count(&total).Error
	return total, err
}

func countCommissionLogsFromDailyStats(filter CommissionLogFilter) (int64, error) {
	if filter.StartTime == 0 && filter.EndTime == 0 {
		var total int64
		tx := DB.Model(&EmployeeCommissionDailyStat{}).
			Select("COALESCE(SUM(record_count), 0)")
		if filter.EmployeeUserId != 0 {
			tx = tx.Where("employee_user_id = ?", filter.EmployeeUserId)
		}
		err := tx.Scan(&total).Error
		return total, err
	}

	plan, err := ResolveBusinessStatsQueryPlan(filter.StartTime, filter.EndTime)
	if err != nil {
		return 0, err
	}

	var total int64
	for _, r := range plan.CoveredRanges {
		count, err := countCommissionLogsFromDailyRange(r.StartDate, r.EndDate, filter.EmployeeUserId)
		if err != nil {
			return 0, err
		}
		total += count
	}
	for _, r := range plan.UncoveredRanges {
		count, err := countCommissionLogsFromLedgerRange(filter, r.StartDate, unixDayEnd(r.EndDate))
		if err != nil {
			return 0, err
		}
		total += count
	}
	for _, r := range plan.DetailRanges {
		count, err := countCommissionLogsFromLedgerRange(filter, r.StartTime, r.EndTime)
		if err != nil {
			return 0, err
		}
		total += count
	}
	return total, nil
}

func countCommissionLogs(filter CommissionLogFilter) (int64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	version, err := FinancialCleanupVersion(ctx, CleanupCommission, filter.StartTime)
	if err != nil {
		return 0, err
	}
	if version == "" && canCountCommissionLogsFromDaily(filter) {
		return countCommissionLogsFromDailyStats(filter)
	}
	var total int64
	tx := applyCommissionLogFilter(DB.WithContext(ctx).Model(&EmployeeCommissionLog{}), filter)
	err = tx.Count(&total).Error
	return total, err
}

// GetCommissionLogs 查询提成日志（管理员用，支持多条件筛选）。
func GetCommissionLogs(filter CommissionLogFilter) ([]*EmployeeCommissionLog, int64, error) {
	var logs []*EmployeeCommissionLog

	total, err := countCommissionLogs(filter)
	if err != nil {
		return nil, 0, err
	}

	offset := (filter.Page - 1) * filter.PageSize
	tx := applyCommissionLogFilter(DB.Model(&EmployeeCommissionLog{}), filter)
	if err := tx.Order("created_at DESC").Offset(offset).Limit(filter.PageSize).Find(&logs).Error; err != nil {
		return nil, 0, err
	}
	return logs, total, nil
}

type CommissionSummaryItem struct {
	EmployeeUserId  int   `json:"employee_user_id"`
	TotalRevenue    int64 `json:"total_revenue_quota"`
	TotalCost       int64 `json:"total_cost_quota"`
	TotalProfit     int64 `json:"total_profit_quota"`
	TotalCommission int64 `json:"total_commission_quota"`
	RecordCount     int64 `json:"record_count"`
}

// GetCommissionSummary 按员工汇总提成统计，优先使用日聚合统计。
type CommissionResetPeriodStatFilter struct {
	EmployeeUserId int
	ResetStartedAt int64
	StartTime      int64
	EndTime        int64
	Page           int
	PageSize       int
}

type EmployeeCommissionResetPeriodStatItem struct {
	ResetStartedAt     int64   `json:"reset_started_at"`
	EmployeeUserId     int     `json:"employee_user_id"`
	PeriodKey          string  `json:"period_key"`
	Timezone           string  `json:"timezone"`
	RevenueQuota       int64   `json:"revenue_quota"`
	CostQuota          int64   `json:"cost_quota"`
	ProfitQuota        int64   `json:"profit_quota"`
	CommissionQuota    int64   `json:"commission_quota"`
	RecordCount        int64   `json:"record_count"`
	TotalRevenueUsd    float64 `json:"total_revenue_usd"`
	TotalCostUsd       float64 `json:"total_cost_usd"`
	TotalProfitUsd     float64 `json:"total_profit_usd"`
	TotalCommissionUsd float64 `json:"total_commission_usd"`
}

type CommissionCalendarDayStat struct {
	StatDate        int64   `json:"stat_date"`
	Date            string  `json:"date"`
	RevenueQuota    int64   `json:"revenue_quota"`
	CostQuota       int64   `json:"cost_quota"`
	ProfitQuota     int64   `json:"profit_quota"`
	CommissionQuota int64   `json:"commission_quota"`
	RecordCount     int64   `json:"record_count"`
	RevenueUsd      float64 `json:"revenue_usd"`
	CostUsd         float64 `json:"cost_usd"`
	ProfitUsd       float64 `json:"profit_usd"`
	CommissionUsd   float64 `json:"commission_usd"`
}

type CommissionCalendarSummary struct {
	RevenueQuota    int64   `json:"revenue_quota"`
	CostQuota       int64   `json:"cost_quota"`
	ProfitQuota     int64   `json:"profit_quota"`
	CommissionQuota int64   `json:"commission_quota"`
	RecordCount     int64   `json:"record_count"`
	RevenueUsd      float64 `json:"revenue_usd"`
	CostUsd         float64 `json:"cost_usd"`
	ProfitUsd       float64 `json:"profit_usd"`
	CommissionUsd   float64 `json:"commission_usd"`
	// RecalcCommissionQuota 按员工当前等级费率重算的本期提成（= 本期业绩 × 当前等级费率）。
	// 仅在 employeeUserId > 0 且员工有绑定等级时填充。
	RecalcCommissionQuota int64 `json:"recalc_commission_quota,omitempty"`
}

type resetBaselineSummary struct {
	BaselineResetAt int64
}

type EmployeeCurrentResetPeriodStat struct {
	EmployeeUserId  int
	ResetStartedAt  int64
	ResetEndedAt    int64
	PeriodKey       string
	Timezone        string
	RevenueQuota    int64
	CostQuota       int64
	ProfitQuota     int64
	CommissionQuota int64
	RecordCount     int64
}

type CommissionCalendarStats struct {
	Days             []*CommissionCalendarDayStat `json:"days"`
	Summary          CommissionCalendarSummary    `json:"summary"`
	PeriodStartAt    int64                        `json:"period_start_at"`
	PeriodEndAt      int64                        `json:"period_end_at"`
	PeriodBoundaryAt int64                        `json:"period_boundary_at"`
	PeriodKey        string                       `json:"period_key"`
	Timezone         string                       `json:"timezone"`
	// IsHistorical 标记本次查询是否为历史周期（非当前本期）。历史周期按【当前统计口径】解析出的
	// 周期边界切片（自然月模式=自然月边界；重置日模式=重置日周期边界），跨所有旧桶按 stat_date 聚合；
	// 提成用「业绩 × 该期等级费率」重算（历史等级由 employee_tier_logs 还原），而非当前费率。
	IsHistorical bool `json:"is_historical,omitempty"`
	// 以下字段仅在按单个员工筛选时填充：该员工在所查周期内生效的等级信息。
	// 历史周期取当期结束时刻的等级（由 employee_tier_logs 还原），当前周期取现等级。
	EmployeeTierLevel int     `json:"employee_tier_level,omitempty"`
	EmployeeTierRate  float64 `json:"employee_tier_rate,omitempty"`
	EmployeeTierGroup string  `json:"employee_tier_group,omitempty"`
	// 以下为「应达等级」提示字段（仅单员工历史周期填充，纯只读、不改任何等级）：
	// 当该期业绩已达更高等级阈值、但历史等级未提升时，TierUnderpromoted=true，前端据此在
	// 历史等级徽标旁提示「业绩已达 Lx，历史等级未提升」。见
	// docs/employee-performance-adjustment-design.md。
	EligibleTierLevel int     `json:"eligible_tier_level,omitempty"`
	EligibleTierRate  float64 `json:"eligible_tier_rate,omitempty"`
	TierUnderpromoted bool    `json:"tier_underpromoted,omitempty"`
}

func normalizeCommissionResetPeriodStatFilter(filter CommissionResetPeriodStatFilter) CommissionResetPeriodStatFilter {
	if filter.Page < 1 {
		filter.Page = 1
	}
	if filter.PageSize < 1 || filter.PageSize > 100 {
		filter.PageSize = 20
	}
	return filter
}

func loadResetBaselineByEmployeeUserIds(employeeUserIds []int) (map[int]resetBaselineSummary, error) {
	items := make(map[int]resetBaselineSummary, len(employeeUserIds))
	if len(employeeUserIds) == 0 {
		return items, nil
	}
	type baselineRow struct {
		UserId          int
		BaselineResetAt int64
	}
	var rows []baselineRow
	if err := DB.Model(&EmployeeTierLevel{}).Select("user_id, baseline_reset_at").Where("user_id IN ?", employeeUserIds).Scan(&rows).Error; err != nil {
		return nil, err
	}
	for _, row := range rows {
		items[row.UserId] = resetBaselineSummary{
			BaselineResetAt: row.BaselineResetAt,
		}
	}
	return items, nil
}

func GetCurrentResetPeriodStatsByEmployeeUserIds(employeeUserIds []int) (map[int]EmployeeCurrentResetPeriodStat, error) {
	items := make(map[int]EmployeeCurrentResetPeriodStat, len(employeeUserIds))
	if len(employeeUserIds) == 0 {
		return items, nil
	}
	baselinesByUserId, err := loadResetBaselineByEmployeeUserIds(employeeUserIds)
	if err != nil {
		return nil, err
	}
	currentPeriod := ResolveCommissionMonthlyPeriod(time.Now().Unix())
	resetStartedAtByUserId := make(map[int]int64, len(employeeUserIds))
	for _, employeeUserId := range employeeUserIds {
		resetStartedAt := currentPeriod.PeriodStartAt
		if baseline := baselinesByUserId[employeeUserId]; baseline.BaselineResetAt > 0 {
			resetStartedAt = baseline.BaselineResetAt
		}
		resetStartedAtByUserId[employeeUserId] = resetStartedAt
	}
	type aggRow struct {
		EmployeeUserId  int
		ResetStartedAt  int64
		RevenueQuota    int64
		CostQuota       int64
		ProfitQuota     int64
		CommissionQuota int64
		RecordCount     int64
	}
	// 收集所有唯一的 reset_started_at 值并下推到 DB，避免跨月扫描历史数据。
	// 若不过滤 reset_started_at，随月份增加扫描量线性劣化（12 月 = 12 倍数据）。
	uniqueResets := make([]int64, 0, 2)
	seenResets := make(map[int64]bool, 2)
	for _, v := range resetStartedAtByUserId {
		if !seenResets[v] {
			seenResets[v] = true
			uniqueResets = append(uniqueResets, v)
		}
	}

	var rows []aggRow
	if err := DB.Model(&EmployeeCommissionResetPeriodDailyStat{}).
		Select("employee_user_id, reset_started_at, SUM(revenue_quota) as revenue_quota, SUM(cost_quota) as cost_quota, SUM(profit_quota) as profit_quota, SUM(commission_quota) as commission_quota, SUM(record_count) as record_count").
		Where("employee_user_id IN ? AND reset_started_at IN ?", employeeUserIds, uniqueResets).
		Group("employee_user_id, reset_started_at").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	cfg := operation_setting.GetCommissionTierResetSetting()
	loc, tz := operation_setting.ResolveCommissionTierResetLocation(cfg.Timezone)
	for _, row := range rows {
		if resetStartedAtByUserId[row.EmployeeUserId] != row.ResetStartedAt {
			continue
		}
		periodKey := time.Unix(row.ResetStartedAt, 0).In(loc).Format("2006-01-02")
		items[row.EmployeeUserId] = EmployeeCurrentResetPeriodStat{
			EmployeeUserId:  row.EmployeeUserId,
			ResetStartedAt:  row.ResetStartedAt,
			PeriodKey:       periodKey,
			Timezone:        tz,
			RevenueQuota:    row.RevenueQuota,
			CostQuota:       row.CostQuota,
			ProfitQuota:     row.ProfitQuota,
			CommissionQuota: row.CommissionQuota,
			RecordCount:     row.RecordCount,
		}
	}
	return items, nil
}

func commissionStatDayStart(ts int64) int64 {
	return localDayStart(ts)
}

func commissionStatDateKey(statDate int64, timezone string) string {
	loc, _ := commissionMonthlyStatLocation(timezone)
	return time.Unix(statDate, 0).In(loc).Format("2006-01-02")
}

func GetCommissionResetPeriodStats(filter CommissionResetPeriodStatFilter) ([]*EmployeeCommissionResetPeriodStatItem, int64, error) {
	filter = normalizeCommissionResetPeriodStatFilter(filter)
	type aggRow struct {
		EmployeeUserId  int
		ResetStartedAt  int64
		RevenueQuota    int64
		CostQuota       int64
		ProfitQuota     int64
		CommissionQuota int64
		RecordCount     int64
	}
	base := DB.Model(&EmployeeCommissionResetPeriodDailyStat{}).
		Select("employee_user_id, reset_started_at, SUM(revenue_quota) as revenue_quota, SUM(cost_quota) as cost_quota, SUM(profit_quota) as profit_quota, SUM(commission_quota) as commission_quota, SUM(record_count) as record_count").
		Group("employee_user_id, reset_started_at").
		Order("reset_started_at DESC, commission_quota DESC")
	if filter.EmployeeUserId != 0 {
		base = base.Where("employee_user_id = ?", filter.EmployeeUserId)
		if filter.ResetStartedAt != 0 {
			base = base.Where("reset_started_at = ?", filter.ResetStartedAt)
		} else {
			baselinesByUserId, err := loadResetBaselineByEmployeeUserIds([]int{filter.EmployeeUserId})
			if err != nil {
				return nil, 0, err
			}
			currentBaseline := baselinesByUserId[filter.EmployeeUserId]
			if currentBaseline.BaselineResetAt > 0 {
				base = base.Where("reset_started_at = ?", currentBaseline.BaselineResetAt)
			} else {
				currentPeriod := ResolveCommissionMonthlyPeriod(time.Now().Unix())
				base = base.Where("reset_started_at = ?", currentPeriod.PeriodStartAt)
			}
		}
	} else if filter.ResetStartedAt != 0 {
		base = base.Where("reset_started_at = ?", filter.ResetStartedAt)
	}
	if filter.EndTime != 0 {
		base = base.Where("reset_started_at <= ?", filter.EndTime)
	}
	var allRows []aggRow
	if err := base.Scan(&allRows).Error; err != nil {
		return nil, 0, err
	}
	total := int64(len(allRows))
	if total == 0 {
		return []*EmployeeCommissionResetPeriodStatItem{}, 0, nil
	}
	cfg := operation_setting.GetCommissionTierResetSetting()
	loc, tz := operation_setting.ResolveCommissionTierResetLocation(cfg.Timezone)
	offset := (filter.Page - 1) * filter.PageSize
	if offset >= len(allRows) {
		return []*EmployeeCommissionResetPeriodStatItem{}, total, nil
	}
	end := offset + filter.PageSize
	if end > len(allRows) {
		end = len(allRows)
	}
	items := make([]*EmployeeCommissionResetPeriodStatItem, 0, end-offset)
	if offset < len(allRows) {
		for _, row := range allRows[offset:end] {
			periodKey := time.Unix(row.ResetStartedAt, 0).In(loc).Format("2006-01-02")
			items = append(items, &EmployeeCommissionResetPeriodStatItem{
				ResetStartedAt:     row.ResetStartedAt,
				EmployeeUserId:     row.EmployeeUserId,
				PeriodKey:          periodKey,
				Timezone:           tz,
				RevenueQuota:       row.RevenueQuota,
				CostQuota:          row.CostQuota,
				ProfitQuota:        row.ProfitQuota,
				CommissionQuota:    row.CommissionQuota,
				RecordCount:        row.RecordCount,
				TotalRevenueUsd:    common.QuotaToUSD(row.RevenueQuota),
				TotalCostUsd:       common.QuotaToUSD(row.CostQuota),
				TotalProfitUsd:     common.QuotaToUSD(row.ProfitQuota),
				TotalCommissionUsd: common.QuotaToUSD(row.CommissionQuota),
			})
		}
	}
	return items, total, nil
}

// resolveEmployeeTierAt 还原单个员工在时刻 at 生效的 tier_id（见 resolveEmployeeTiersAt）。
func resolveEmployeeTierAt(userId int, at int64) int64 {
	return resolveEmployeeTiersAt([]int{userId}, at)[userId]
}

// resolveEmployeeTiersAt 批量还原一组员工在时刻 at 生效的 tier_id，用于历史周期
// 「历史业绩 × 历史等级费率」的重算与等级展示。规则（对每个 user）：
//   - 取 employee_tier_logs 中 operated_at <= at 的最近一条变更的 to_tier_id；
//   - 若 at 之前没有任何变更记录，则取最早一条变更的 from_tier_id（首次变更前的等级）；
//   - 仍无记录时退回当前等级。
//
// 全过程固定 3 条查询（与员工数无关）：等级变更很少，日志表相对日统计表极小，
// 拉取候选行后在 Go 内按 user 取首条（已按 operated_at 排序），三库一致（Rule 2）。
func resolveEmployeeTiersAt(userIds []int, at int64) map[int]int64 {
	result := make(map[int]int64, len(userIds))
	if len(userIds) == 0 {
		return result
	}
	type logRow struct {
		UserId     int
		ToTierId   int64
		FromTierId int64
	}
	// 1) operated_at <= at 的最近一条变更 → to_tier_id（按 user 取首条）。
	var recent []logRow
	if err := DB.Model(&EmployeeTierLog{}).
		Select("user_id, to_tier_id, from_tier_id").
		Where("user_id IN ? AND operated_at <= ?", userIds, at).
		Order("user_id ASC, operated_at DESC, id DESC").
		Find(&recent).Error; err == nil {
		for _, r := range recent {
			if _, ok := result[r.UserId]; !ok && r.ToTierId != 0 {
				result[r.UserId] = r.ToTierId
			}
		}
	}
	// 2) at 之前无变更的用户：取其最早一条变更的 from_tier_id。
	missing := make([]int, 0)
	for _, uid := range userIds {
		if _, ok := result[uid]; !ok {
			missing = append(missing, uid)
		}
	}
	if len(missing) > 0 {
		var earliest []logRow
		if err := DB.Model(&EmployeeTierLog{}).
			Select("user_id, to_tier_id, from_tier_id").
			Where("user_id IN ?", missing).
			Order("user_id ASC, operated_at ASC, id ASC").
			Find(&earliest).Error; err == nil {
			seen := make(map[int]bool, len(missing))
			for _, r := range earliest {
				if !seen[r.UserId] {
					seen[r.UserId] = true
					if r.FromTierId != 0 {
						result[r.UserId] = r.FromTierId
					}
				}
			}
		}
	}
	// 3) 仍缺失：回退当前等级。
	stillMissing := make([]int, 0)
	for _, uid := range userIds {
		if _, ok := result[uid]; !ok {
			stillMissing = append(stillMissing, uid)
		}
	}
	if len(stillMissing) > 0 {
		if lvls, err := GetTierLevelsByUserIds(stillMissing); err == nil {
			for uid, lvl := range lvls {
				if lvl != nil && lvl.TierId != 0 {
					result[uid] = lvl.TierId
				}
			}
		}
	}
	return result
}

func GetCommissionCalendarStats(startTime, endTime int64, employeeUserId int) (*CommissionCalendarStats, error) {
	if startTime <= 0 || endTime <= 0 || startTime > endTime {
		return &CommissionCalendarStats{Days: []*CommissionCalendarDayStat{}}, nil
	}
	period := ResolveCommissionMonthlyPeriod(startTime)
	boundaryAt := period.PeriodEndAt + 1
	// 是否为历史周期：所查周期起点 != "当前本期"起点。历史周期不再按 baseline 锚定，
	// 而是按【当前口径】解析出的周期边界（period.PeriodStartAt~PeriodEndAt，自然月模式=自然月、
	// 重置日模式=重置日周期）跨所有旧桶按 stat_date 聚合，与日历展示的周期边界完全一致——
	// 这样切换统计方式后，上个月按旧口径落桶的数据仍能按新口径完整重组显示。
	currentPeriodStart := ResolveCommissionMonthlyPeriod(time.Now().Unix()).PeriodStartAt
	isHistorical := period.PeriodStartAt != currentPeriodStart
	stats := &CommissionCalendarStats{
		Days:             make([]*CommissionCalendarDayStat, 0),
		PeriodStartAt:    period.PeriodStartAt,
		PeriodEndAt:      period.PeriodEndAt,
		PeriodBoundaryAt: boundaryAt,
		PeriodKey:        period.PeriodKey,
		Timezone:         period.Timezone,
		IsHistorical:     isHistorical,
	}
	queryResetStartedAt := period.PeriodStartAt
	queryEndAt := period.PeriodEndAt

	type calendarDailyRow struct {
		StatDate        int64
		RevenueQuota    int64
		CostQuota       int64
		ProfitQuota     int64
		CommissionQuota int64
		RecordCount     int64
	}
	if !isHistorical && employeeUserId > 0 {
		baselinesByUserId, err := loadResetBaselineByEmployeeUserIds([]int{employeeUserId})
		if err != nil {
			return nil, err
		}
		baseline := baselinesByUserId[employeeUserId]
		if baseline.BaselineResetAt > 0 {
			// 已执行过重置：用 BaselineResetAt 查询，确保只显示重置后的数据。
			queryResetStartedAt = baseline.BaselineResetAt
		}
		// 若 BaselineResetAt=0（从未重置），queryResetStartedAt 保持 period.PeriodStartAt。
	}
	if queryEndAt > endTime {
		queryEndAt = endTime
	}
	tx := DB.Model(&EmployeeCommissionResetPeriodDailyStat{}).
		Select("stat_date, " +
			"COALESCE(SUM(revenue_quota),0) AS revenue_quota, " +
			"COALESCE(SUM(cost_quota),0) AS cost_quota, " +
			"COALESCE(SUM(profit_quota),0) AS profit_quota, " +
			"COALESCE(SUM(commission_quota),0) AS commission_quota, " +
			"COALESCE(SUM(record_count),0) AS record_count")
	switch {
	case isHistorical && employeeUserId > 0:
		// 历史周期·单员工：按当前口径的周期边界切片，跨所有旧桶按 stat_date 聚合（不限定 reset_started_at）。
		tx = tx.Where(
			"employee_user_id = ? AND stat_date >= ? AND stat_date <= ?",
			employeeUserId,
			commissionStatDayStart(period.PeriodStartAt),
			commissionStatDayStart(queryEndAt),
		)
	case isHistorical:
		// 历史周期·全员：仅按当前口径周期边界内的 stat_date 聚合在职员工数据，跨所有旧桶合并。
		tx = tx.Joins(
			"JOIN employee_profiles ON employee_profiles.user_id = employee_commission_reset_period_daily_stats.employee_user_id AND employee_profiles.status = ?",
			1,
		).Where(
			"employee_commission_reset_period_daily_stats.stat_date >= ? AND employee_commission_reset_period_daily_stats.stat_date <= ?",
			commissionStatDayStart(period.PeriodStartAt),
			commissionStatDayStart(queryEndAt),
		)
	case employeeUserId > 0:
		tx = tx.Where(
			"reset_started_at = ? AND stat_date >= ? AND stat_date <= ? AND employee_user_id = ?",
			queryResetStartedAt,
			commissionStatDayStart(queryResetStartedAt),
			commissionStatDayStart(queryEndAt),
			employeeUserId,
		)
	default:
		// 当前本期·全员模式：匹配两种情形：
		// 1. 已执行过重置（baseline_reset_at > 0）：reset_started_at = baseline_reset_at
		// 2. 从未重置（baseline_reset_at = 0）：reset_started_at = period.PeriodStartAt
		tx = tx.Joins(
			"JOIN employee_profiles ON employee_profiles.user_id = employee_commission_reset_period_daily_stats.employee_user_id AND employee_profiles.status = ?",
			1,
		).Joins(
			"JOIN employee_tier_levels ON employee_tier_levels.user_id = employee_commission_reset_period_daily_stats.employee_user_id"+
				" AND (employee_tier_levels.baseline_reset_at = employee_commission_reset_period_daily_stats.reset_started_at"+
				" OR (employee_tier_levels.baseline_reset_at = 0 AND employee_commission_reset_period_daily_stats.reset_started_at = ?))",
			period.PeriodStartAt,
		).Where(
			"employee_commission_reset_period_daily_stats.stat_date >= ? AND employee_commission_reset_period_daily_stats.stat_date <= ?",
			commissionStatDayStart(period.PeriodStartAt),
			commissionStatDayStart(queryEndAt),
		)
	}
	var aggRows []calendarDailyRow
	if err := tx.Group("stat_date").Scan(&aggRows).Error; err != nil {
		return nil, err
	}

	dayStats := make(map[string]*CommissionCalendarDayStat, len(aggRows))
	for _, r := range aggRows {
		date := commissionStatDateKey(r.StatDate, period.Timezone)
		day := dayStats[date]
		if day == nil {
			day = &CommissionCalendarDayStat{
				StatDate: r.StatDate,
				Date:     date,
			}
			dayStats[date] = day
		}
		day.RevenueQuota += r.RevenueQuota
		day.CostQuota += r.CostQuota
		day.ProfitQuota += r.ProfitQuota
		day.CommissionQuota += r.CommissionQuota
		day.RecordCount += r.RecordCount
		stats.Summary.RevenueQuota += r.RevenueQuota
		stats.Summary.CostQuota += r.CostQuota
		stats.Summary.ProfitQuota += r.ProfitQuota
		stats.Summary.CommissionQuota += r.CommissionQuota
		stats.Summary.RecordCount += r.RecordCount
	}

	for _, day := range dayStats {
		day.RevenueUsd = common.QuotaToUSD(day.RevenueQuota)
		day.CostUsd = common.QuotaToUSD(day.CostQuota)
		day.ProfitUsd = common.QuotaToUSD(day.ProfitQuota)
		day.CommissionUsd = common.QuotaToUSD(day.CommissionQuota)
		stats.Days = append(stats.Days, day)
	}
	sort.Slice(stats.Days, func(i, j int) bool {
		return stats.Days[i].Date < stats.Days[j].Date
	})

	stats.Summary.RevenueUsd = common.QuotaToUSD(stats.Summary.RevenueQuota)
	stats.Summary.CostUsd = common.QuotaToUSD(stats.Summary.CostQuota)
	stats.Summary.ProfitUsd = common.QuotaToUSD(stats.Summary.ProfitQuota)
	stats.Summary.CommissionUsd = common.QuotaToUSD(stats.Summary.CommissionQuota)

	tiers := GetAllTiersCached()
	tierById := make(map[int64]*EmployeeCommissionTier, len(tiers))
	for _, t := range tiers {
		tierById[t.Id] = t
	}

	// 提成重算统一为「业绩 × 该期等级费率」，本期与历史仅差在用哪个等级：
	//   - 当前本期：员工现等级费率；
	//   - 历史周期：由 employee_tier_logs 还原的当期等级费率（历史业绩 × 历史等级）。
	// 历史等级取"当期结束时刻"生效的等级。结果写入 RecalcCommissionQuota，
	// 前端优先展示它（回退 commission_quota）。
	if employeeUserId > 0 {
		// 单员工：本期业绩合计 × 该期等级费率，并回填等级徽章字段。
		var tierId int64
		if isHistorical {
			tierId = resolveEmployeeTierAt(employeeUserId, period.PeriodEndAt)
		} else if tierLevels, err := GetTierLevelsByUserIds([]int{employeeUserId}); err == nil {
			if lvl, ok := tierLevels[employeeUserId]; ok {
				tierId = lvl.TierId
			}
		}
		if tierId != 0 {
			if t, ok := tierById[tierId]; ok {
				stats.Summary.RecalcCommissionQuota = int64(float64(stats.Summary.ProfitQuota) * t.Rate)
				stats.EmployeeTierLevel = t.Level
				stats.EmployeeTierRate = t.Rate
				stats.EmployeeTierGroup = t.Group

				// 应达等级提示：在该员工分组内取阈值 <= 本期业绩(USD) 的最高等级。
				// 仅历史周期且应达等级高于历史等级时标记 under-promoted（纯展示，不改等级）。
				profitUsd := stats.Summary.ProfitUsd
				var best *EmployeeCommissionTier
				for _, cand := range tiers {
					if cand.Group != t.Group {
						continue
					}
					if profitUsd >= cand.ThresholdUsd {
						if best == nil || cand.Level > best.Level {
							best = cand
						}
					}
				}
				if best != nil {
					stats.EligibleTierLevel = best.Level
					stats.EligibleTierRate = best.Rate
					stats.TierUnderpromoted = isHistorical && best.Level > t.Level
				}
			}
		}
	} else {
		// 全员模式：按员工分组求各自本期业绩，再乘以各自「该期等级」费率后求和。
		type empProfitRow struct {
			EmployeeUserId int
			ProfitQuota    int64
		}
		var empProfits []empProfitRow
		aggTx := DB.Model(&EmployeeCommissionResetPeriodDailyStat{}).
			Select("employee_commission_reset_period_daily_stats.employee_user_id AS employee_user_id, COALESCE(SUM(profit_quota),0) AS profit_quota")
		if isHistorical {
			// 历史周期：按当前口径周期边界内的 stat_date 跨所有旧桶聚合在职员工利润（不限定 reset_started_at）。
			aggTx = aggTx.Joins(
				"JOIN employee_profiles ON employee_profiles.user_id = employee_commission_reset_period_daily_stats.employee_user_id AND employee_profiles.status = ?",
				1,
			).Where(
				"employee_commission_reset_period_daily_stats.stat_date >= ? AND employee_commission_reset_period_daily_stats.stat_date <= ?",
				commissionStatDayStart(period.PeriodStartAt),
				commissionStatDayStart(queryEndAt),
			)
		} else {
			// 当前本期：沿用 baseline 锚定的桶匹配。
			aggTx = aggTx.Joins(
				"JOIN employee_profiles ON employee_profiles.user_id = employee_commission_reset_period_daily_stats.employee_user_id AND employee_profiles.status = ?",
				1,
			).Joins(
				"JOIN employee_tier_levels ON employee_tier_levels.user_id = employee_commission_reset_period_daily_stats.employee_user_id"+
					" AND (employee_tier_levels.baseline_reset_at = employee_commission_reset_period_daily_stats.reset_started_at"+
					" OR (employee_tier_levels.baseline_reset_at = 0 AND employee_commission_reset_period_daily_stats.reset_started_at = ?))",
				period.PeriodStartAt,
			).Where(
				"employee_commission_reset_period_daily_stats.stat_date >= ? AND employee_commission_reset_period_daily_stats.stat_date <= ?",
				commissionStatDayStart(period.PeriodStartAt),
				commissionStatDayStart(queryEndAt),
			)
		}
		aggTx = aggTx.Group("employee_commission_reset_period_daily_stats.employee_user_id")
		if err := aggTx.Scan(&empProfits).Error; err == nil && len(empProfits) > 0 {
			empIds := make([]int, 0, len(empProfits))
			for _, ep := range empProfits {
				empIds = append(empIds, ep.EmployeeUserId)
			}
			// 该期等级：历史周期从变更日志还原，本期取现等级。
			tierIdByUser := make(map[int]int64, len(empIds))
			if isHistorical {
				tierIdByUser = resolveEmployeeTiersAt(empIds, period.PeriodEndAt)
			} else if tierLevels, err := GetTierLevelsByUserIds(empIds); err == nil {
				for uid, lvl := range tierLevels {
					if lvl != nil {
						tierIdByUser[uid] = lvl.TierId
					}
				}
			}
			var totalRecalc int64
			for _, ep := range empProfits {
				if tid := tierIdByUser[ep.EmployeeUserId]; tid != 0 {
					if t, ok := tierById[tid]; ok {
						totalRecalc += int64(float64(ep.ProfitQuota) * t.Rate)
					}
				}
			}
			stats.Summary.RecalcCommissionQuota = totalRecalc
		}
	}

	return stats, nil
}

func GetCommissionSummary(startTime, endTime int64) ([]*CommissionSummaryItem, error) {
	stats, err := GetCommissionStatsByEmployee(startTime, endTime, 0)
	if err != nil {
		return nil, err
	}
	items := make([]*CommissionSummaryItem, 0, len(stats))
	for _, stat := range stats {
		items = append(items, &CommissionSummaryItem{
			EmployeeUserId:  stat.EmployeeUserId,
			TotalRevenue:    stat.TotalRevenue,
			TotalCost:       stat.TotalCost,
			TotalProfit:     stat.TotalProfit,
			TotalCommission: stat.TotalCommission,
			RecordCount:     stat.RecordCount,
		})
	}
	return items, nil
}

// ============================================================================
// 经营概览（财务统计）聚合
// ============================================================================

// CommissionTotals 提成相关流量的总计（仅员工归属流量）。
type CommissionTotals struct {
	TotalRevenue    int64 `json:"total_revenue"`
	TotalCost       int64 `json:"total_cost"`
	TotalProfit     int64 `json:"total_profit"`
	TotalCommission int64 `json:"total_commission"`
	RecordCount     int64 `json:"record_count"`
}

// Deprecated: GetCommissionTotals 已被 AdminCommissionOverview 中的内联计算替代。
// 保留供其他可能的调用方使用。若需在概览中使用，优先通过 GetCommissionStatsByEmployeeWithPlan 取全量再求和。
func GetCommissionTotals(startTime, endTime int64) (CommissionTotals, error) {
	return getCommissionTotalsFromStats(startTime, endTime)
}

func getCommissionTotalsFromDailyRange(startDate, endDate int64) (CommissionTotals, error) {
	return getCommissionTotalsFromDailyRangeWithContext(nil, startDate, endDate)
}

func getCommissionTotalsFromDailyRangeWithContext(ctx context.Context, startDate, endDate int64) (CommissionTotals, error) {
	var t CommissionTotals
	err := DB.WithContext(safeDBContext(ctx)).Model(&EmployeeCommissionDailyStat{}).
		Select("COALESCE(SUM(revenue_quota),0) as total_revenue, "+
			"COALESCE(SUM(cost_quota),0) as total_cost, "+
			"COALESCE(SUM(profit_quota),0) as total_profit, "+
			"COALESCE(SUM(commission_quota),0) as total_commission, "+
			"COALESCE(SUM(record_count),0) as record_count").
		Where("stat_date >= ? AND stat_date <= ?", startDate, endDate).
		Scan(&t).Error
	return t, err
}

func getCommissionTotalsFromLedgerRange(ctx context.Context, startTime, endTime int64) (CommissionTotals, error) {
	var t CommissionTotals
	err := DB.WithContext(safeDBContext(ctx)).Model(&EmployeeCommissionLog{}).
		Select("COALESCE(SUM(revenue_quota),0) as total_revenue, "+
			"COALESCE(SUM(cost_quota),0) as total_cost, "+
			"COALESCE(SUM(profit_quota),0) as total_profit, "+
			"COALESCE(SUM(commission_quota),0) as total_commission, "+
			"COUNT(*) as record_count").
		Where("created_at >= ? AND created_at <= ?", startTime, endTime).
		Scan(&t).Error
	return t, err
}

func getCommissionTotalsByEmployeeFromDailyRange(employeeUserId int, startDate, endDate int64) (CommissionTotals, error) {
	var t CommissionTotals
	err := DB.Model(&EmployeeCommissionDailyStat{}).
		Select("COALESCE(SUM(revenue_quota),0) as total_revenue, "+
			"COALESCE(SUM(cost_quota),0) as total_cost, "+
			"COALESCE(SUM(profit_quota),0) as total_profit, "+
			"COALESCE(SUM(commission_quota),0) as total_commission, "+
			"COALESCE(SUM(record_count),0) as record_count").
		Where("employee_user_id = ? AND stat_date >= ? AND stat_date <= ?", employeeUserId, startDate, endDate).
		Scan(&t).Error
	return t, err
}

func addCommissionTotals(dst *CommissionTotals, src CommissionTotals) {
	dst.TotalRevenue += src.TotalRevenue
	dst.TotalCost += src.TotalCost
	dst.TotalProfit += src.TotalProfit
	dst.TotalCommission += src.TotalCommission
	dst.RecordCount += src.RecordCount
}

// GetCommissionTotalsWithPlan sums commission totals from daily aggregates and
// ledger ranges according to the resolved business stats query plan.
func GetCommissionTotalsWithPlan(plan *ResolvedQueryPlan) (CommissionTotals, error) {
	var totals CommissionTotals
	for _, r := range plan.CoveredRanges {
		t, err := getCommissionTotalsFromDailyRangeWithContext(plan.Context, r.StartDate, r.EndDate)
		if err != nil {
			return CommissionTotals{}, err
		}
		addCommissionTotals(&totals, t)
	}
	for _, r := range plan.UncoveredRanges {
		t, err := getCommissionTotalsFromLedgerRange(plan.Context, r.StartDate, unixDayEnd(r.EndDate))
		if err != nil {
			return CommissionTotals{}, err
		}
		addCommissionTotals(&totals, t)
	}
	for _, r := range plan.DetailRanges {
		t, err := getCommissionTotalsFromLedgerRange(plan.Context, r.StartTime, r.EndTime)
		if err != nil {
			return CommissionTotals{}, err
		}
		addCommissionTotals(&totals, t)
	}
	return totals, nil
}

// GetCommissionTotalsByEmployee 汇总指定员工的提成流量总计。
func GetCommissionTotalsByEmployee(employeeUserId int) (CommissionTotals, error) {
	plan, err := ResolveBusinessStatsDailyOnlyQueryPlan(0, 0)
	if err != nil {
		return CommissionTotals{}, err
	}
	var totals CommissionTotals
	for _, r := range plan.CoveredRanges {
		t, err := getCommissionTotalsByEmployeeFromDailyRange(employeeUserId, r.StartDate, r.EndDate)
		if err != nil {
			return CommissionTotals{}, err
		}
		addCommissionTotals(&totals, t)
	}
	return totals, nil
}

// CommissionEmployeeStat 按员工汇总。
type CommissionEmployeeStat struct {
	EmployeeUserId  int   `json:"employee_user_id"`
	TotalRevenue    int64 `json:"total_revenue"`
	TotalCost       int64 `json:"total_cost"`
	TotalProfit     int64 `json:"total_profit"`
	TotalCommission int64 `json:"total_commission"`
	RecordCount     int64 `json:"record_count"`
}

// GetCommissionStatsByEmployee 按员工分组汇总，优先使用日聚合统计。
func GetCommissionStatsByEmployee(startTime, endTime int64, limit int) ([]*CommissionEmployeeStat, error) {
	resolved, err := ResolveBusinessStatsDailyOnlyQueryPlan(startTime, endTime)
	if err != nil {
		return nil, err
	}
	return GetCommissionStatsByEmployeeWithPlan(resolved, limit)
}

// GetCommissionStatsByEmployeeIds 仅汇总指定员工 ID 的提成统计，用于分页列表只查当前页数据。
func GetCommissionStatsByEmployeeIds(employeeUserIds []int) ([]*CommissionEmployeeStat, error) {
	var items []*CommissionEmployeeStat
	tx := DB.Model(&EmployeeCommissionDailyStat{}).
		Select("employee_user_id, " +
			"COALESCE(SUM(revenue_quota),0) as total_revenue, " +
			"COALESCE(SUM(cost_quota),0) as total_cost, " +
			"COALESCE(SUM(profit_quota),0) as total_profit, " +
			"COALESCE(SUM(commission_quota),0) as total_commission, " +
			"COALESCE(SUM(record_count),0) as record_count").
		Group("employee_user_id").
		Order("total_commission DESC")
	if len(employeeUserIds) > 0 {
		tx = tx.Where("employee_user_id IN ?", employeeUserIds)
	}
	err := tx.Scan(&items).Error
	return items, err
}

// CreateCommissionLog 写入提成日志（幂等）。
//
// 通过 log_id 唯一索引 + ON CONFLICT DO NOTHING 实现去重：
// 同一笔消费日志（log_id）重复结算时只会落库一次。
// 返回 inserted 表示本次是否真正插入了新记录；调用方据此决定是否累加汇总，
// 避免并发/重试场景下重复计提。
//
// 注意：log_id<=0 时会存为 NULL，无法依赖唯一索引去重；
// 这类记录直接插入并视为已插入，正常消费链路 log_id 恒为正值。
// GetCustomerCommissionTotal 返回指定员工从指定客户获得的累计提成额度。
func GetCustomerCommissionTotal(employeeUserId, customerUserId int) int64 {
	totals, err := GetCustomerCommissionTotals(employeeUserId, []int{customerUserId})
	if err != nil {
		common.SysLog("failed to get customer commission total: " + err.Error())
		return 0
	}
	return totals[customerUserId]
}

// GetCustomerCommissionTotals returns commission totals for the requested customers
// from the employee-customer daily aggregate table. Paged customer views must not
// aggregate employee_commission_logs directly.
func GetCustomerCommissionTotals(employeeUserId int, customerUserIds []int) (map[int]int64, error) {
	totals := make(map[int]int64, len(customerUserIds))
	if employeeUserId == 0 || len(customerUserIds) == 0 {
		return totals, nil
	}
	type row struct {
		CustomerUserId  int
		CommissionQuota int64
	}
	var rows []row
	err := DB.Model(&EmployeeCustomerCommissionDailyStat{}).
		Select("customer_user_id, COALESCE(SUM(commission_quota), 0) as commission_quota").
		Where("employee_user_id = ? AND customer_user_id IN ?", employeeUserId, customerUserIds).
		Group("customer_user_id").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		totals[r.CustomerUserId] = r.CommissionQuota
	}
	return totals, nil
}

func CreateCommissionLog(log *EmployeeCommissionLog) (inserted bool, err error) {
	if log.CreatedAt == 0 {
		log.CreatedAt = time.Now().Unix()
	}
	if log.LogId != nil && *log.LogId > 0 {
		if !memDedupCommissionLogId(*log.LogId) {
			return false, nil
		}
	} else {
		log.LogId = nil
	}
	var insertedRows int64
	err = DB.Transaction(func(tx *gorm.DB) error {
		_, rows, err := PrepareFinancialDetails(tx, nil, []*EmployeeCommissionLog{log})
		if err != nil || len(rows) == 0 {
			return err
		}
		result := tx.Omit("id").Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "log_id"}},
			DoNothing: true,
		}).Create(log)
		insertedRows = result.RowsAffected
		return result.Error
	})
	if err != nil {
		return false, err
	}
	if insertedRows == 0 {
		return false, nil
	}
	BufferCommissionDailyStat(log)
	return true, nil
}
