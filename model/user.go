package model

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/bytedance/gopkg/util/gopool"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const UserNameMaxLength = 32

var userSortColumns = map[string]string{
	"id":            "id",
	"username":      "username",
	"quota":         "quota",
	"group":         "group",
	"created_at":    "created_at",
	"last_login_at": "last_login_at",
}

type UserSortOptions struct {
	SortBy    string
	SortOrder string
}

func NewUserSortOptions(sortBy string, sortOrder string) UserSortOptions {
	normalizedSortBy := strings.ToLower(strings.TrimSpace(sortBy))
	normalizedSortOrder := strings.ToLower(strings.TrimSpace(sortOrder))
	if _, ok := userSortColumns[normalizedSortBy]; !ok {
		normalizedSortBy = "id"
		normalizedSortOrder = "desc"
	} else if normalizedSortOrder != "asc" {
		normalizedSortOrder = "desc"
	}

	return UserSortOptions{
		SortBy:    normalizedSortBy,
		SortOrder: normalizedSortOrder,
	}
}

func (options UserSortOptions) Apply(query *gorm.DB) *gorm.DB {
	columnName, ok := userSortColumns[options.SortBy]
	if !ok {
		columnName = "id"
	}
	q := query.Order(clause.OrderByColumn{
		Column: clause.Column{Name: columnName},
		Desc:   options.SortOrder != "asc",
	})
	if columnName != "id" {
		q = q.Order(clause.OrderByColumn{
			Column: clause.Column{Name: "id"},
			Desc:   true,
		})
	}
	return q
}

func resolveUserSortOptions(sortOptions []UserSortOptions) UserSortOptions {
	if len(sortOptions) == 0 {
		return NewUserSortOptions("", "")
	}
	return sortOptions[0]
}

// User if you add sensitive fields, don't forget to clean them in setupLogin function.
// Otherwise, the sensitive information will be saved on local storage in plain text!
type User struct {
	LoginProtection          *UserLoginProtection `json:"login_protection,omitempty" gorm:"-:all"`
	ClaudeStreamValidation   *bool                `json:"claude_stream_validation" gorm:"-:all"`
	StreamProtocolValidation *bool                `json:"stream_protocol_validation" gorm:"-:all"`

	Id                   int            `json:"id" gorm:"index:idx_users_security_assignees,priority:4;index:idx_users_customer_audit,priority:3"`
	Username             string         `json:"username" gorm:"unique;index" validate:"max=32"`
	Password             string         `json:"password" gorm:"not null;" validate:"min=8,max=128"`
	HasPassword          bool           `json:"-" gorm:"-:all"`
	OriginalPassword     string         `json:"original_password" gorm:"-:all"` // this field is only for Password change verification, don't save it to database!
	DisplayName          string         `json:"display_name" gorm:"index" validate:"max=32"`
	Role                 int            `json:"role" gorm:"type:int;default:1;index:idx_users_security_assignees,priority:1;index:idx_users_customer_audit,priority:2"` // admin, common
	Status               int            `json:"status" gorm:"type:int;default:1;index:idx_users_security_assignees,priority:2"`                                         // enabled, disabled
	Email                string         `json:"email" gorm:"index" validate:"max=50"`
	GitHubId             string         `json:"github_id" gorm:"column:github_id;index"`
	DiscordId            string         `json:"discord_id" gorm:"column:discord_id;index"`
	OidcId               string         `json:"oidc_id" gorm:"column:oidc_id;index"`
	WeChatId             string         `json:"wechat_id" gorm:"column:wechat_id;index"`
	TelegramId           string         `json:"telegram_id" gorm:"column:telegram_id;index"`
	VerificationCode     string         `json:"verification_code" gorm:"-:all"`                         // this field is only for Email verification, don't save it to database!
	AccessToken          *string        `json:"-" gorm:"type:char(32);column:access_token;uniqueIndex"` // this token is for system management
	AccessTokenCreatedAt *int64         `json:"-" gorm:"type:bigint;column:access_token_created_at"`
	Quota                int            `json:"quota" gorm:"type:int;default:0"`
	UsedQuota            int            `json:"used_quota" gorm:"type:int;default:0;column:used_quota"` // used quota
	RequestCount         int            `json:"request_count" gorm:"type:int;default:0;"`               // request number
	Group                string         `json:"group" gorm:"type:varchar(64);default:'default'"`
	GroupRatios          string         `json:"group_ratios" gorm:"type:text"` // 用户专属分组倍率覆盖，JSON: {"group": ratio}；空视为无覆盖
	ExcludedChannelIDs   string         `json:"-" gorm:"type:text;column:excluded_channel_ids"`
	AffCode              string         `json:"aff_code" gorm:"type:varchar(32);column:aff_code;uniqueIndex"`
	AffCount             int            `json:"aff_count" gorm:"type:int;default:0;column:aff_count"`
	AffQuota             int            `json:"aff_quota" gorm:"type:int;default:0;column:aff_quota"`           // 邀请剩余额度
	AffHistoryQuota      int            `json:"aff_history_quota" gorm:"type:int;default:0;column:aff_history"` // 邀请历史额度
	InviterId            int            `json:"inviter_id" gorm:"type:int;column:inviter_id;index;index:idx_users_customer_audit,priority:1"`
	DeletedAt            gorm.DeletedAt `gorm:"index;index:idx_users_security_assignees,priority:3;index:idx_users_customer_audit,priority:4"`
	LinuxDOId            string         `json:"linux_do_id" gorm:"column:linux_do_id;index"`
	Setting              string         `json:"setting" gorm:"type:text;column:setting"`
	Remark               string         `json:"remark,omitempty" gorm:"type:varchar(255)" validate:"max=255"`
	StripeCustomer       string         `json:"stripe_customer" gorm:"type:varchar(64);column:stripe_customer;index"`
	CreatedAt            int64          `json:"created_at" gorm:"autoCreateTime;column:created_at"`
	LastLoginAt          int64          `json:"last_login_at" gorm:"default:0;column:last_login_at"`
	AuthVersion          int64          `json:"-" gorm:"type:bigint;not null;default:1;column:auth_version"`

	StreamResponseTimeout     int    `json:"stream_response_timeout" gorm:"type:int;not null;default:0;column:stream_response_timeout"`
	StreamResponseTimeoutMode string `json:"stream_response_timeout_mode" gorm:"type:varchar(32);not null;default:'first_output';column:stream_response_timeout_mode"`
	StreamTotalTimeout        int    `json:"stream_total_timeout" gorm:"type:int;not null;default:0;column:stream_total_timeout"`
	NonStreamResponseTimeout  int    `json:"non_stream_response_timeout" gorm:"type:int;not null;default:0;column:non_stream_response_timeout"`
	NonStreamTotalTimeout     int    `json:"non_stream_total_timeout" gorm:"type:int;not null;default:0;column:non_stream_total_timeout"`
	NonStreamTimeoutBilling   string `json:"non_stream_timeout_billing" gorm:"type:varchar(16);not null;default:'refund';column:non_stream_timeout_billing"`
	// RetryTimes: 0 inherits the group/global quota, -1 disables retry (one attempt).
	RetryTimes int `json:"retry_times" gorm:"type:int;not null;default:0;column:retry_times"`
	// ProfileVersion 版本化缓存里「不影响鉴权」的字段（用户名、邮箱、设置、专属倍率、超时、重试等）：
	// 每一次改写这些字段的数据库写入都在同一条 UPDATE 或同一事务里用 profile_version + 1 自增
	// （EditWithTx、UpdateWithTx、UpdateUserSetting、ClearBinding("email")、充值补填邮箱、
	// 分组删除清理），任何路径都不从旧读值回写它。这些字段变更不递增 AuthVersion（否则会踢掉
	// 用户会话），缓存写入改由它拦住写入前读到的旧快照（design §14.2）。
	ProfileVersion int64 `json:"-" gorm:"type:bigint;not null;default:0;column:profile_version"`

	// 非持久化：仅在用户搜索（分配客户场景）中填充
	IsAssignedCustomer     bool   `json:"is_assigned_customer,omitempty" gorm:"-:all"`
	AssignedEmployeeUserId int    `json:"assigned_employee_user_id,omitempty" gorm:"-:all"`
	AssignedEmployeeName   string `json:"assigned_employee_name,omitempty" gorm:"-:all"`
	InviterRemark          string `json:"inviter_remark,omitempty" gorm:"-:all"`

	// 非持久化：RBAC 管理员权限矩阵
	AdminPermissions map[string]map[string]bool `json:"admin_permissions,omitempty" gorm:"-:all"`
}

func (user *User) ToBaseUser() *UserBase {
	cache := &UserBase{
		Id:                 user.Id,
		Group:              user.Group,
		GroupRatios:        user.GroupRatios,
		ExcludedChannelIDs: user.ExcludedChannelIDs,
		Quota:              user.Quota,
		Status:             user.Status,
		Role:               user.Role,
		Username:           user.Username,
		Setting:            user.Setting,
		Email:              user.Email,
		AuthVersion:        user.AuthVersion,
		CacheSchema:        userCacheSchemaVersion,
	}
	cache.StreamResponseTimeout = user.StreamResponseTimeout
	if cache.ExcludedChannelIDs == "" {
		cache.ExcludedChannelIDs = "[]"
	}
	cache.StreamResponseTimeoutMode = strings.TrimSpace(user.StreamResponseTimeoutMode)
	if cache.StreamResponseTimeoutMode == "" {
		cache.StreamResponseTimeoutMode = constant.RelayStreamResponseTimeoutModeFirstOutput
	}
	cache.StreamTotalTimeout = user.StreamTotalTimeout
	cache.NonStreamResponseTimeout = user.NonStreamResponseTimeout
	cache.NonStreamTotalTimeout = user.NonStreamTotalTimeout
	cache.RetryTimes = user.RetryTimes
	cache.ProfileVersion = user.ProfileVersion
	cache.NonStreamTimeoutBilling = strings.TrimSpace(user.NonStreamTimeoutBilling)
	if cache.NonStreamTimeoutBilling == "" {
		cache.NonStreamTimeoutBilling = constant.NonStreamTimeoutBillingRefund
	}
	return cache
}

// Deprecated: 旧版面板访问令牌，仅在升级后的过渡期内使用；删除 users.access_token 列时一并移除。
func (user *User) GetAccessToken() string {
	if user.AccessToken == nil {
		return ""
	}
	return *user.AccessToken
}

// Deprecated: 旧版面板访问令牌，仅在升级后的过渡期内使用；删除 users.access_token 列时一并移除。
func (user *User) SetAccessToken(token string) {
	user.AccessToken = &token
}

// RevokeUserAccessToken returns the generation actually revoked under the row lock.
//
// Deprecated: 旧版面板访问令牌，仅在升级后的过渡期内使用；删除 users.access_token 列时一并移除。
func RevokeUserAccessToken(id int) (string, error) {
	var tokenRef string
	err := DB.Transaction(func(tx *gorm.DB) error {
		var user User
		if err := lockForUpdate(tx).Select("id", "access_token").First(&user, id).Error; err != nil {
			return err
		}
		tokenRef = AccessTokenFingerprint(user.GetAccessToken())
		if tokenRef == "" {
			return nil
		}
		return tx.Model(&User{}).Where("id = ?", id).Updates(map[string]any{"access_token": nil, "access_token_created_at": nil}).Error
	})
	return tokenRef, err
}

func (user *User) GetSetting() dto.UserSetting {
	setting := dto.UserSetting{}
	if user.Setting != "" {
		err := common.Unmarshal([]byte(user.Setting), &setting)
		if err != nil {
			setting.ClaudeStreamValidation = nil
			setting.StreamProtocolValidation = nil
			common.SysLog(common.LogText("failed to unmarshal setting: %s", err.Error()))
		}
	}
	return setting
}

func (user *User) SetSetting(setting dto.UserSetting) {
	settingBytes, err := common.Marshal(setting)
	if err != nil {
		common.SysLog(common.LogText("failed to marshal setting: %s", err.Error()))
		return
	}
	user.Setting = string(settingBytes)
}

func UpdateUserSetting(userId int, setting dto.UserSetting, audit ...*AuditChanges) error {
	if userId == 0 {
		return common.NewMessage("ID is empty!")
	}
	settingBytes, err := common.Marshal(setting)
	if err != nil {
		return err
	}
	// setting is a cached field: bump profile_version and publish the whole row
	// like EditWithTx, so a cache fill that read the row before this write
	// cannot land afterwards and restore the old setting.
	var beforeSetting, afterSetting string
	if err = DB.Transaction(func(tx *gorm.DB) error {
		var current User
		if err := lockForUpdate(tx).Select("id", "setting").First(&current, userId).Error; err != nil {
			return err
		}
		merged, err := preserveUserStreamValidation(string(settingBytes), current.Setting)
		if err != nil {
			return err
		}
		beforeSetting, afterSetting = current.Setting, merged
		return tx.Model(&User{}).Where("id = ?", userId).Updates(map[string]any{
			"setting": merged, "profile_version": gorm.Expr("profile_version + ?", 1),
		}).Error
	}); err != nil {
		return err
	}
	if changes := optionalAudit(audit); changes != nil {
		target := SelfAuditTarget("user", userId, userId, "")
		target.Consistency = "atomic"
		changes.Add(target, AuditFields{"setting": beforeSetting}, AuditFields{"setting": afterSetting})
	}
	return PublishUserAuthCache(userId)
}

// userBindColumns 允许通过 UpdateUserBindColumn 更新的第三方账号绑定列白名单。
// 列名只可能来自代码内部的 provider 实现，白名单是防御纵深，不依赖调用方自律。
var userBindColumns = map[string]bool{
	"github_id":   true,
	"discord_id":  true,
	"oidc_id":     true,
	"linux_do_id": true,
	"wechat_id":   true,
}

// UpdateUserBindColumn 第三方账号绑定字段的专用更新。
// 绑定操作必须只写绑定列：若改为“读取完整用户 → 改一个字段 → 整体更新”，
// 读快照期间并发发生的封禁、降权或分组变更会被旧快照覆盖恢复。
// 角色、状态、分组只允许通过各自带锁/CAS 的专用方法修改。
func UpdateUserBindColumn(userId int, column string, value string) error {
	if userId <= 0 {
		return common.NewMessage("ID is empty!")
	}
	if !userBindColumns[column] {
		return fmt.Errorf("invalid user bind column: %s", column)
	}
	return DB.Model(&User{}).Where("id = ?", userId).Update(column, value).Error
}

// 根据用户角色生成默认的边栏配置
func generateDefaultSidebarConfigForRole(userRole int) string {
	defaultConfig := map[string]any{}

	// 聊天区域 - 所有用户都可以访问
	defaultConfig["chat"] = map[string]any{
		"enabled":    true,
		"playground": true,
		"chat":       true,
	}

	// 控制台区域 - 所有用户都可以访问
	defaultConfig["console"] = map[string]any{
		"enabled":    true,
		"detail":     true,
		"token":      true,
		"log":        true,
		"midjourney": true,
		"task":       true,
	}

	// 个人中心区域 - 所有用户都可以访问
	defaultConfig["personal"] = map[string]any{
		"enabled":  true,
		"topup":    true,
		"personal": true,
	}

	// 管理员区域 - 根据角色决定
	if userRole == common.RoleAdminUser {
		// 管理员可以访问管理员区域，但不能访问系统设置
		defaultConfig["admin"] = map[string]any{
			"enabled":    true,
			"channel":    true,
			"models":     true,
			"redemption": true,
			"user":       true,
			"setting":    false, // 管理员不能访问系统设置
		}
	} else if userRole == common.RoleRootUser {
		// 超级管理员可以访问所有功能
		defaultConfig["admin"] = map[string]any{
			"enabled":    true,
			"channel":    true,
			"models":     true,
			"redemption": true,
			"user":       true,
			"setting":    true,
		}
	}
	// 普通用户不包含admin区域

	// 转换为JSON字符串
	configBytes, err := common.Marshal(defaultConfig)
	if err != nil {
		common.SysLog(common.LogText("failed to generate the default sidebar config: %s", err.Error()))
		return ""
	}

	return string(configBytes)
}

// CheckUserExistOrDeleted check if user exist or deleted, if not exist, return false, nil, if deleted or exist, return true, nil
func CheckUserExistOrDeleted(username string, email string) (bool, error) {
	var user User

	// err := DB.Unscoped().First(&user, "username = ? or email = ?", username, email).Error
	// check email if empty
	var err error
	email = NormalizeEmail(email)
	if email == "" {
		err = DB.Unscoped().First(&user, "username = ?", username).Error
	} else {
		err = DB.Unscoped().First(&user, "username = ? or LOWER(email) = ?", username, email).Error
	}
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// not exist, return false, nil
			return false, nil
		}
		// other error, return false, err
		return false, err
	}
	// exist, return true, nil
	return true, nil
}

func NormalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

func emailQuery(tx *gorm.DB, email string) *gorm.DB {
	if tx == nil {
		tx = DB
	}
	return tx.Unscoped().Model(&User{}).Where("LOWER(email) = ?", NormalizeEmail(email))
}

func CountUsersByEmail(email string) (int64, error) {
	email = NormalizeEmail(email)
	if email == "" {
		return 0, nil
	}
	var count int64
	err := emailQuery(DB, email).Count(&count).Error
	return count, err
}

func IsEmailAvailable(email string, excludeUserID int) (bool, error) {
	email = NormalizeEmail(email)
	if email == "" {
		return true, nil
	}
	query := emailQuery(DB, email)
	if excludeUserID > 0 {
		query = query.Where("id <> ?", excludeUserID)
	}
	var count int64
	if err := query.Count(&count).Error; err != nil {
		return false, err
	}
	return count == 0, nil
}

func EnsureEmailAvailable(email string, excludeUserID int) error {
	available, err := IsEmailAvailable(email, excludeUserID)
	if err != nil {
		return err
	}
	if !available {
		return ErrEmailAlreadyTaken
	}
	return nil
}

// withNormalizedEmailLock serializes concurrent writers that target the same
// normalized email inside tx, so a "check then write" sequence cannot be raced
// by two transactions. It must be called inside an active transaction; the lock
// is scoped to that transaction and released on commit/rollback.
//
//   - PostgreSQL: transaction-level advisory lock keyed by the normalized email.
//   - MySQL (default REPEATABLE READ): a locking read that takes a next-key/gap
//     lock on the email index, blocking concurrent inserts of the same value.
//   - SQLite: no explicit lock; the single-writer model already serializes the
//     write, so a racing second write fails instead of duplicating.
//
// An empty email is allowed to repeat and needs no serialization.
func withNormalizedEmailLock(tx *gorm.DB, email string, fn func(tx *gorm.DB) error) error {
	if err := lockNormalizedEmail(tx, email); err != nil {
		return err
	}
	return fn(tx)
}

func lockNormalizedEmail(tx *gorm.DB, email string) error {
	email = NormalizeEmail(email)
	if email == "" {
		return nil
	}
	switch {
	case common.UsingMainDatabase(common.DatabaseTypePostgreSQL):
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?))", email).Error; err != nil {
			return err
		}
	case common.UsingMainDatabase(common.DatabaseTypeMySQL):
		var ids []int
		if err := tx.Raw("SELECT id FROM users WHERE email = ? FOR UPDATE", email).Scan(&ids).Error; err != nil {
			return err
		}
	}
	return nil
}

func GetMaxUserId() int {
	var user User
	DB.Unscoped().Last(&user)
	return user.Id
}

func fillUserAssignmentInfo(users []*User) {
	if len(users) == 0 {
		return
	}

	userIds := make([]int, 0, len(users))
	for _, u := range users {
		userIds = append(userIds, u.Id)
	}

	type assignRow struct {
		CustomerUserId      int
		EmployeeUserId      int
		EmployeeUsername    string
		EmployeeDisplayName string
	}
	assignMap := make(map[int]assignRow)

	var cpRows []assignRow
	_ = DB.Table("customer_profiles").
		Select("customer_profiles.customer_user_id, customer_profiles.employee_user_id, u.username as employee_username, u.display_name as employee_display_name").
		Joins("JOIN users u ON u.id = customer_profiles.employee_user_id").
		Where("customer_profiles.customer_user_id IN ?", userIds).
		Scan(&cpRows).Error
	for _, row := range cpRows {
		assignMap[row.CustomerUserId] = row
	}

	var inviterRows []assignRow
	_ = DB.Table("users AS cu").
		Select("cu.id as customer_user_id, eu.id as employee_user_id, eu.username as employee_username, eu.display_name as employee_display_name").
		Joins("JOIN users eu ON eu.id = cu.inviter_id").
		Joins("JOIN employee_profiles ep ON ep.user_id = cu.inviter_id AND ep.status = 1").
		Where("cu.id IN ? AND cu.inviter_id IS NOT NULL AND cu.inviter_id != 0", userIds).
		Scan(&inviterRows).Error
	for _, row := range inviterRows {
		if _, exists := assignMap[row.CustomerUserId]; !exists {
			assignMap[row.CustomerUserId] = row
		}
	}

	for _, u := range users {
		if row, ok := assignMap[u.Id]; ok {
			u.IsAssignedCustomer = true
			u.AssignedEmployeeUserId = row.EmployeeUserId
			if row.EmployeeDisplayName != "" {
				u.AssignedEmployeeName = row.EmployeeDisplayName
			} else {
				u.AssignedEmployeeName = row.EmployeeUsername
			}
		}
	}
}

func fillUserInviterRemarks(users []*User) {
	if len(users) == 0 {
		return
	}

	inviterIdSet := make(map[int]struct{})
	for _, u := range users {
		if u.InviterId > 0 {
			inviterIdSet[u.InviterId] = struct{}{}
		}
	}
	if len(inviterIdSet) == 0 {
		return
	}

	inviterIds := make([]int, 0, len(inviterIdSet))
	for id := range inviterIdSet {
		inviterIds = append(inviterIds, id)
	}

	var inviters []*User
	if err := DB.Unscoped().Select("id, remark").Where("id IN ?", inviterIds).Find(&inviters).Error; err != nil {
		common.SysLog(fmt.Sprintf("failed to fill inviter remarks: %v", err))
		return
	}

	remarkById := make(map[int]string, len(inviters))
	for _, inviter := range inviters {
		remarkById[inviter.Id] = inviter.Remark
	}

	for _, u := range users {
		u.InviterRemark = remarkById[u.InviterId]
	}
}

func GetAllUsers(pageInfo *common.PageInfo, sortOptions ...UserSortOptions) (users []*User, total int64, err error) {
	// Start transaction
	tx := DB.Begin()
	if tx.Error != nil {
		return nil, 0, tx.Error
	}
	defer func() {
		if r := recover(); r != nil {
			tx.Rollback()
		}
	}()

	// Get total count within transaction
	err = tx.Unscoped().Model(&User{}).Count(&total).Error
	if err != nil {
		tx.Rollback()
		return nil, 0, err
	}

	// Get paginated users within same transaction
	order := resolveUserSortOptions(sortOptions)
	err = order.Apply(tx.Unscoped()).Limit(pageInfo.GetPageSize()).Offset(pageInfo.GetStartIdx()).Omit("password", "access_token").Find(&users).Error
	if err != nil {
		tx.Rollback()
		return nil, 0, err
	}

	// Commit transaction
	if err = tx.Commit().Error; err != nil {
		return nil, 0, err
	}

	fillUserInviterRemarks(users)

	return users, total, nil
}

type UserSearchOptions struct {
	Sort                UserSortOptions
	HasExclusiveRatio   *bool
	ExclusiveRatioGroup string
}

func SearchUsers(keyword string, group string, role *int, status *int, excludeEmployees bool, excludeAdmins bool, excludeAssignedCustomers bool, startIdx int, num int, options ...UserSearchOptions) ([]*User, int64, error) {
	var users []*User
	var total int64
	var err error

	// 开始事务
	tx := DB.Begin()
	if tx.Error != nil {
		return nil, 0, tx.Error
	}
	defer func() {
		if r := recover(); r != nil {
			tx.Rollback()
		}
	}()

	// 构建基础查询
	query := tx.Unscoped().Model(&User{})
	var searchOptions UserSearchOptions
	if len(options) > 0 {
		searchOptions = options[0]
	}
	if searchOptions.HasExclusiveRatio != nil || searchOptions.ExclusiveRatioGroup != "" {
		present := true
		if searchOptions.HasExclusiveRatio != nil {
			present = *searchOptions.HasExclusiveRatio
		}
		query = filterUsersByExclusiveRatio(query, present, searchOptions.ExclusiveRatioGroup)
	}

	// 构建搜索条件
	likeCondition := "username LIKE ? OR email LIKE ? OR display_name LIKE ?"
	likeArgs := []any{"%" + keyword + "%", "%" + keyword + "%", "%" + keyword + "%"}

	// 尝试将关键字转换为整数ID
	keywordInt, err := strconv.Atoi(keyword)
	if err == nil {
		// 如果是数字，同时搜索ID和其他字段
		likeCondition = "users.id = ? OR " + likeCondition
		likeArgs = append([]any{keywordInt}, likeArgs...)
	}

	query = query.Where("("+likeCondition+")", likeArgs...)
	if group != "" {
		query = query.Where(commonGroupCol+" = ?", group)
	}
	if role != nil {
		query = query.Where("role = ?", *role)
	}
	if status != nil {
		if *status == -1 {
			query = query.Where("deleted_at IS NOT NULL")
		} else {
			query = query.Where("deleted_at IS NULL").Where("status = ?", *status)
		}
	}
	if excludeAdmins {
		query = query.Where("role < ?", common.RoleAdminUser)
	}
	if excludeEmployees {
		query = query.Where(
			"users.id NOT IN (?)",
			DB.Model(&EmployeeProfile{}).Select("user_id").Where("status = ?", 1),
		)
	}
	if excludeAssignedCustomers {
		query = query.Where(
			"users.id NOT IN (?)",
			DB.Model(&CustomerProfile{}).Select("customer_user_id"),
		).Where(
			"users.id NOT IN (?)",
			DB.Model(&User{}).
				Select("users.id").
				Joins("JOIN employee_profiles ON employee_profiles.user_id = users.inviter_id AND employee_profiles.status = ?", 1).
				Where("users.inviter_id IS NOT NULL AND users.inviter_id != 0"),
		)
	}

	// 获取总数
	err = query.Count(&total).Error
	if err != nil {
		tx.Rollback()
		return nil, 0, err
	}

	// 获取分页数据
	order := searchOptions.Sort
	err = order.Apply(query.Omit("password", "access_token")).Limit(num).Offset(startIdx).Find(&users).Error
	if err != nil {
		tx.Rollback()
		return nil, 0, err
	}

	// 提交事务
	if err = tx.Commit().Error; err != nil {
		return nil, 0, err
	}

	fillUserAssignmentInfo(users)
	fillUserInviterRemarks(users)

	return users, total, nil
}

func GetUserById(id int, selectAll bool) (*User, error) {
	if id == 0 {
		return nil, common.NewMessage("ID is empty!")
	}
	user := User{Id: id}
	var err error = nil
	if selectAll {
		err = DB.First(&user, "id = ?", id).Error
	} else {
		err = DB.Omit("password", "access_token").First(&user, "id = ?", id).Error
	}
	return &user, err
}

// GetUsersByIds 批量查询用户（只取 id/username/display_name），返回 id→User 映射。
func GetUsersByIds(ids []int) (map[int]*User, error) {
	if len(ids) == 0 {
		return map[int]*User{}, nil
	}
	var users []*User
	err := DB.Select("id, username, display_name, email, remark").Where("id IN ?", ids).Find(&users).Error
	if err != nil {
		return nil, err
	}
	result := make(map[int]*User, len(users))
	for _, u := range users {
		result[u.Id] = u
	}
	return result, nil
}

func UpdateUserRemark(userId int, remark string) error {
	if err := DB.Model(&User{}).Where("id = ?", userId).Update("remark", remark).Error; err != nil {
		return err
	}
	return invalidateUserCache(userId)
}

func GetUsersByIdsUnscoped(ids []int) (map[int]*User, error) {
	return GetUsersByIdsUnscopedWithContext(context.Background(), ids)
}

func GetUsersByIdsUnscopedWithContext(ctx context.Context, ids []int) (map[int]*User, error) {
	if len(ids) == 0 {
		return map[int]*User{}, nil
	}
	var users []*User
	err := DB.WithContext(safeDBContext(ctx)).Unscoped().Select("id, username, display_name").Where("id IN ?", ids).Find(&users).Error
	if err != nil {
		return nil, err
	}
	result := make(map[int]*User, len(users))
	for _, u := range users {
		result[u.Id] = u
	}
	return result, nil
}

// GetSelfUserById reads dashboard profile data and password existence in one
// query. The password hash and management access token are never selected.
func GetSelfUserById(id int) (*User, error) {
	if id == 0 {
		return nil, common.NewMessage("ID is empty!")
	}
	var profile struct {
		User
		HasPassword bool `gorm:"column:has_password"`
	}
	err := DB.Model(&User{}).Select([]string{
		"id", "username", "display_name", "role", "status", "email",
		"github_id", "discord_id", "oidc_id", "wechat_id", "telegram_id",
		"group", "quota", "used_quota", "request_count", "aff_code", "aff_count",
		"aff_quota", "aff_history", "inviter_id", "linux_do_id", "setting",
		"stripe_customer", "auth_version",
		"CASE WHEN password <> '' THEN 1 ELSE 0 END AS has_password",
	}).First(&profile, "id = ?", id).Error
	profile.User.HasPassword = profile.HasPassword
	return &profile.User, err
}

func GetUserIdByAffCode(affCode string) (int, error) {
	if affCode == "" {
		return 0, errors.New("affiliate code is empty")
	}
	var user User
	err := DB.Select("id").First(&user, "aff_code = ?", affCode).Error
	return user.Id, err
}

// DeleteUserById soft-deletes a user and returns how many scoped access tokens
// were deleted with it.
func DeleteUserById(id int) (int64, error) {
	if id == 0 {
		return 0, common.NewMessage("ID is empty!")
	}
	user := User{Id: id}
	return user.Delete()
}

// HardDeleteUserById permanently deletes a user and returns how many scoped
// access tokens were deleted with it.
func HardDeleteUserById(id int) (int64, error) {
	if id == 0 {
		return 0, common.NewMessage("ID is empty!")
	}
	user := User{Id: id}
	return user.HardDelete()
}

// inviteUser credits the inviter with targeted increments. A whole-row Save of
// a row read earlier would write back every column as read, rolling back
// concurrent edits and profile_version (the cache would then reject every
// fill for this user until the profile floor expires).
func inviteUser(inviterId int) error {
	result := DB.Model(&User{}).Where("id = ?", inviterId).Updates(map[string]any{
		"aff_count":   gorm.Expr("aff_count + ?", 1),
		"aff_quota":   gorm.Expr("aff_quota + ?", common.QuotaForInviter),
		"aff_history": gorm.Expr("aff_history + ?", common.QuotaForInviter),
	})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

func (user *User) TransferAffQuotaToQuota(quota int) error {
	// 检查quota是否小于最小额度
	if float64(quota) < common.QuotaPerUnit {
		return common.NewMessage("Minimum transfer quota is {{min}}!", map[string]any{"min": logger.FormatQuota(common.QuotaFromFloat(common.QuotaPerUnit))})
	}

	// 开始数据库事务
	tx := DB.Begin()
	if tx.Error != nil {
		return tx.Error
	}
	defer tx.Rollback() // 确保在函数退出时事务能回滚

	// 加锁查询用户以确保数据一致性
	err := lockForUpdate(tx).First(user, user.Id).Error
	if err != nil {
		return err
	}

	// 再次检查用户的AffQuota是否足够
	if user.AffQuota < quota {
		return common.NewMessage("Invitation quota is insufficient!")
	}

	// 更新用户额度：只写这两列（整行 Save 会把读到的其他列原样写回）。
	if err := tx.Model(&User{}).Where("id = ?", user.Id).Updates(map[string]interface{}{
		"aff_quota": gorm.Expr("aff_quota - ?", quota),
		"quota":     gorm.Expr("quota + ?", quota),
	}).Error; err != nil {
		return err
	}
	user.AffQuota -= quota
	user.Quota += quota

	// 提交事务
	if err := tx.Commit().Error; err != nil {
		return err
	}
	rearmWalletQuotaReminderIfRecovered(user.Id)
	return nil
}

func (user *User) prepareForInsert(tx *gorm.DB) error {
	user.Email = NormalizeEmail(user.Email)
	if err := ensureEmailAvailableWithTx(tx, user.Email, 0); err != nil {
		return err
	}
	if user.Password == "" {
		return nil
	}
	var err error
	user.Password, err = common.HashAccountPassword(user.Password)
	return err
}

// BindEmailToUser atomically checks email availability and assigns it to the
// user, serializing concurrent binds of the same email so two accounts cannot
// end up sharing one address. The email is normalized before check and store.
func BindEmailToUser(user *User, email string) error {
	email = NormalizeEmail(email)
	if err := DB.Transaction(func(tx *gorm.DB) error {
		return withNormalizedEmailLock(tx, email, func(tx *gorm.DB) error {
			if err := ensureEmailAvailableWithTx(tx, email, user.Id); err != nil {
				return err
			}
			user.Email = email
			return user.UpdateWithTx(tx, false)
		})
	}); err != nil {
		return err
	}
	return updateUserCache(*user)
}

func ensureEmailAvailableWithTx(tx *gorm.DB, email string, excludeUserID int) error {
	email = NormalizeEmail(email)
	if email == "" {
		return nil
	}
	query := emailQuery(tx, email)
	if excludeUserID > 0 {
		query = query.Where("id <> ?", excludeUserID)
	}
	var count int64
	if err := query.Count(&count).Error; err != nil {
		return err
	}
	if count > 0 {
		return ErrEmailAlreadyTaken
	}
	return nil
}

// BeforeCreate 给没带邀请码的新用户补一个。aff_code 是唯一索引，空串也只能有一行：
// 初始化 root（createRootAccountIfNeed、Setup）不经 Insert、不带邀请码，占住空串后，
// 任何其他不带邀请码的建用户路径都会撞唯一键失败。
func (user *User) BeforeCreate(_ *gorm.DB) error {
	if user.AffCode == "" {
		user.AffCode = common.GetRandomString(4)
	}
	return nil
}

func (user *User) Insert(inviterId int) error {
	if err := DB.Transaction(func(tx *gorm.DB) error {
		return withNormalizedEmailLock(tx, user.Email, func(tx *gorm.DB) error {
			if err := user.prepareForInsert(tx); err != nil {
				return err
			}
			user.Quota = common.QuotaForNewUser
			user.AffCode = common.GetRandomString(4)

			// 初始化用户设置，包括默认的边栏配置
			if user.Setting == "" {
				defaultSetting := dto.UserSetting{}
				// 这里暂时不设置SidebarModules，因为需要在用户创建后根据角色设置
				user.SetSetting(defaultSetting)
			}

			return tx.Create(user).Error
		})
	}); err != nil {
		return err
	}

	user.finishInsert(inviterId)
	return nil
}

func (user *User) finishInsert(inviterId int) {
	// 用户创建成功后，根据角色初始化边栏配置
	// 需要重新获取用户以确保有正确的ID和Role
	var createdUser User
	if err := DB.Where("username = ?", user.Username).First(&createdUser).Error; err == nil {
		// 生成基于角色的默认边栏配置
		defaultSidebarConfig := generateDefaultSidebarConfigForRole(createdUser.Role)
		if defaultSidebarConfig != "" {
			currentSetting := createdUser.GetSetting()
			currentSetting.SidebarModules = defaultSidebarConfig
			createdUser.SetSetting(currentSetting)
			createdUser.Update(false)
			common.SysLog(common.LogText("initialized the sidebar config for new user %s (role: %d)", createdUser.Username, createdUser.Role))
		}
	}

	if common.QuotaForNewUser > 0 {
		RecordLog(user.Id, LogTypeSystem, common.NewMessage("New user sign-up bonus {{quota}}", map[string]any{"quota": logger.FormatQuota(common.QuotaForNewUser)}))
	}
	if inviterId != 0 && operation_setting.IsPaymentComplianceConfirmed() {
		if common.QuotaForInvitee > 0 {
			_ = IncreaseUserQuota(user.Id, common.QuotaForInvitee, true)
			RecordLog(user.Id, LogTypeSystem, common.NewMessage("Invitation code bonus {{quota}}", map[string]any{"quota": logger.FormatQuota(common.QuotaForInvitee)}))
		}
		if common.QuotaForInviter > 0 {
			if !IsEmployee(inviterId) {
				//_ = IncreaseUserQuota(inviterId, common.QuotaForInviter)
				RecordLog(inviterId, LogTypeSystem, common.NewMessage("Bonus for inviting a user {{quota}}", map[string]any{"quota": logger.FormatQuota(common.QuotaForInviter)}))
				_ = inviteUser(inviterId)
			}
		}
	}
}

func (user *User) FinishInsert(inviterId int) {
	user.finishInsert(inviterId)
}

// InsertWithTx inserts a new user within an existing transaction.
// This is used for OAuth registration where user creation and binding need to be atomic.
// Post-creation tasks (sidebar config, logs, inviter rewards) are handled after the transaction commits.
func (user *User) InsertWithTx(tx *gorm.DB, inviterId int) error {
	return withNormalizedEmailLock(tx, user.Email, func(tx *gorm.DB) error {
		if err := user.prepareForInsert(tx); err != nil {
			return err
		}
		user.Quota = common.QuotaForNewUser
		user.AffCode = common.GetRandomString(4)

		// 初始化用户设置
		if user.Setting == "" {
			defaultSetting := dto.UserSetting{}
			user.SetSetting(defaultSetting)
		}

		return tx.Create(user).Error
	})
}

// FinalizeOAuthUserCreation performs post-transaction tasks for OAuth user creation.
// This should be called after the transaction commits successfully.
func (user *User) FinalizeOAuthUserCreation(inviterId int) {
	// 用户创建成功后，根据角色初始化边栏配置
	var createdUser User
	if err := DB.Where("id = ?", user.Id).First(&createdUser).Error; err == nil {
		defaultSidebarConfig := generateDefaultSidebarConfigForRole(createdUser.Role)
		if defaultSidebarConfig != "" {
			currentSetting := createdUser.GetSetting()
			currentSetting.SidebarModules = defaultSidebarConfig
			createdUser.SetSetting(currentSetting)
			createdUser.Update(false)
			common.SysLog(common.LogText("initialized the sidebar config for new user %s (role: %d)", createdUser.Username, createdUser.Role))
		}
	}

	if common.QuotaForNewUser > 0 {
		RecordLog(user.Id, LogTypeSystem, common.NewMessage("New user sign-up bonus {{quota}}", map[string]any{"quota": logger.FormatQuota(common.QuotaForNewUser)}))
	}
	if inviterId != 0 && operation_setting.IsPaymentComplianceConfirmed() {
		if common.QuotaForInvitee > 0 {
			_ = IncreaseUserQuota(user.Id, common.QuotaForInvitee, true)
			RecordLog(user.Id, LogTypeSystem, common.NewMessage("Invitation code bonus {{quota}}", map[string]any{"quota": logger.FormatQuota(common.QuotaForInvitee)}))
		}
		if common.QuotaForInviter > 0 {
			if !IsEmployee(inviterId) {
				RecordLog(inviterId, LogTypeSystem, common.NewMessage("Bonus for inviting a user {{quota}}", map[string]any{"quota": logger.FormatQuota(common.QuotaForInviter)}))
				_ = inviteUser(inviterId)
			}
		}
	}
}

func (user *User) Update(updatePassword bool, audit ...*AuditChanges) error {
	var receipt *AuditChanges
	if optionalAudit(audit) != nil {
		receipt = NewAuditChanges()
	}
	var previousAuthVersion int64
	if err := DB.Model(&User{}).Where("id = ?", user.Id).Select("auth_version").Find(&previousAuthVersion).Error; err != nil {
		return err
	}
	if err := DB.Transaction(func(tx *gorm.DB) error {
		return user.UpdateWithTx(tx, updatePassword, receipt)
	}); err != nil {
		return err
	}
	if receipt != nil {
		audit[0].Merge(receipt)
	}
	if err := updateUserCache(*user); err != nil {
		return err
	}
	if user.AuthVersion > previousAuthVersion {
		_, err := RevokeAllUserSessions(user.Id, "user_security_changed")
		return err
	}
	return nil
}

func (user *User) UpdateWithTx(tx *gorm.DB, updatePassword bool, audit ...*AuditChanges) error {
	var err error
	if updatePassword {
		user.Password, err = common.HashAccountPassword(user.Password)
		if err != nil {
			return err
		}
	}
	newUser := *user
	current := User{}
	if err = lockForUpdate(tx).First(&current, user.Id).Error; err != nil {
		return err
	}
	if newUser.Setting != "" {
		newUser.Setting, err = preserveUserStreamValidation(newUser.Setting, current.Setting)
		if err != nil {
			return err
		}
	}
	// Updates(struct) ignores zero values. Match that behavior when deciding
	// whether this request actually changes authentication-sensitive state;
	// partial self-profile updates intentionally leave role/status/group empty.
	authChanged := (updatePassword && current.Password != newUser.Password) ||
		(newUser.Role != 0 && current.Role != newUser.Role) ||
		(newUser.Status != 0 && current.Status != newUser.Status) ||
		(newUser.Group != "" && current.Group != newUser.Group)
	if authChanged {
		newUser.AuthVersion, err = IncrementUserAuthVersionWithTx(tx, user.Id)
		if err != nil {
			return err
		}
	}
	// Callers pass a full row read earlier (ManageUser, aff code, OAuth/WeChat
	// bind, customer remark), so every non-zero field is written
	// back. For the upstream columns that is upstream's read-modify-write
	// behaviour; the fork's admin-owned columns are omitted so such a call can
	// never undo a concurrent admin edit of them. profile_version is omitted
	// too (a stale value would roll it back) and bumped separately: the
	// written fields can still include cached ones (username, email,
	// setting), and every caller publishes the row afterwards.
	omit := append([]string{
		"access_token",
		"quota",
		"used_quota",
		"request_count",
		"aff_count",
		"aff_quota",
		"aff_history",
		"auth_version",
		"profile_version",
	}, adminOwnedUserColumns...)
	var auditBefore, auditAfter AuditFields
	if optionalAudit(audit) != nil {
		auditBefore, auditAfter = AuditFields{}, AuditFields{}
		old, next := UserAuditSnapshot(&current), UserAuditSnapshot(&newUser)
		for _, key := range []string{"username", "display_name", "email", "role", "status", "group", "remark", "setting"} {
			data, _ := common.Marshal(next[key])
			if string(data) == `""` || string(data) == "0" || string(data) == "null" {
				continue
			}
			auditBefore[key], auditAfter[key] = old[key], next[key]
		}
		if updatePassword && current.Password != newUser.Password {
			auditBefore["password"], auditAfter["password"] = false, true
		}
	}
	if err = tx.Model(&current).Omit(omit...).Updates(newUser).Error; err != nil {
		return err
	}
	if err = tx.Model(&User{}).Where("id = ?", user.Id).Update("profile_version", gorm.Expr("profile_version + ?", 1)).Error; err != nil {
		return err
	}
	if err := tx.First(user, user.Id).Error; err != nil {
		return err
	}
	if optionalAudit(audit) != nil {
		target := AuditTarget("user", user.Id, user.Username)
		target.Consistency = "atomic"
		audit[0].Add(target, auditBefore, auditAfter)
	}
	return nil
}

func (user *User) Edit(updatePassword bool) error {
	var previousAuthVersion int64
	if err := DB.Model(&User{}).Where("id = ?", user.Id).Select("auth_version").Find(&previousAuthVersion).Error; err != nil {
		return err
	}
	if err := DB.Transaction(func(tx *gorm.DB) error {
		return user.EditWithTx(tx, updatePassword)
	}); err != nil {
		return err
	}
	if err := updateUserCache(*user); err != nil {
		return err
	}
	if user.AuthVersion > previousAuthVersion {
		_, err := RevokeAllUserSessions(user.Id, "user_security_changed")
		return err
	}
	return nil
}

// adminOwnedUserColumns are the fork-added user columns that only the admin
// edit (EditWithTx) writes, plus the group-deletion cleanup for group_ratios.
// UpdateWithTx never writes them.
var adminOwnedUserColumns = []string{
	"excluded_channel_ids",
	"group_ratios",
	"stream_response_timeout",
	"stream_response_timeout_mode",
	"stream_total_timeout",
	"non_stream_response_timeout",
	"non_stream_total_timeout",
	"non_stream_timeout_billing",
	"retry_times",
}

// EditWithTx is the admin edit: it writes every admin-owned column, including
// group_ratios.
func (user *User) EditWithTx(tx *gorm.DB, updatePassword bool) error {
	return user.EditWithTxGroupRatios(tx, updatePassword, true)
}

// EditWithTxGroupRatios is EditWithTx with group_ratios written only when
// writeGroupRatios is true. An edit that does not change the exclusive ratios
// must leave the column alone: user.GroupRatios was read before the
// transaction, and writing it back would restore a ratio that the
// group-deletion cleanup removed in between.
func (user *User) EditWithTxGroupRatios(tx *gorm.DB, updatePassword bool, writeGroupRatios bool) error {
	var err error
	if updatePassword {
		user.Password, err = common.HashAccountPassword(user.Password)
		if err != nil {
			return err
		}
	}

	newUser := *user
	updates := map[string]any{
		"username":     newUser.Username,
		"display_name": newUser.DisplayName,
		"group":        newUser.Group,
		"remark":       newUser.Remark,
	}
	if writeGroupRatios {
		updates["group_ratios"] = newUser.GroupRatios
	}
	updates["stream_response_timeout"] = newUser.StreamResponseTimeout
	updates["stream_response_timeout_mode"] = newUser.StreamResponseTimeoutMode
	updates["stream_total_timeout"] = newUser.StreamTotalTimeout
	updates["non_stream_response_timeout"] = newUser.NonStreamResponseTimeout
	updates["non_stream_total_timeout"] = newUser.NonStreamTotalTimeout
	updates["non_stream_timeout_billing"] = newUser.NonStreamTimeoutBilling
	updates["retry_times"] = newUser.RetryTimes
	updates["profile_version"] = gorm.Expr("profile_version + ?", 1)
	if updatePassword {
		updates["password"] = newUser.Password
	}

	current := User{}
	currentQuery := tx
	if user.AdminPermissions != nil {
		// Only permission edits serialize with role changes; ordinary profile
		// updates keep the existing compare-and-swap behavior.
		currentQuery = lockForUpdate(tx)
	}
	if err = currentQuery.First(&current, user.Id).Error; err != nil {
		return err
	}
	authChanged := (updatePassword && current.Password != newUser.Password) || current.Group != newUser.Group
	if authChanged {
		newUser.AuthVersion, err = IncrementUserAuthVersionWithTx(tx, user.Id)
		if err != nil {
			return err
		}
	}
	if err = tx.Model(&current).Updates(updates).Error; err != nil {
		return err
	}
	return tx.First(user, user.Id).Error
}

func (user *User) ClearBinding(bindingType string) error {
	if user.Id == 0 {
		return errors.New("user id is empty")
	}

	bindingColumnMap := map[string]string{
		"email":    "email",
		"github":   "github_id",
		"discord":  "discord_id",
		"oidc":     "oidc_id",
		"wechat":   "wechat_id",
		"telegram": "telegram_id",
		"linuxdo":  "linux_do_id",
	}

	column, ok := bindingColumnMap[bindingType]
	if !ok {
		return errors.New("invalid binding type")
	}

	updates := map[string]interface{}{column: ""}
	if column == "email" {
		// Email is cached: bump profile_version so a cache fill that read the
		// row before this write cannot restore the old address after the
		// publish below.
		updates["profile_version"] = gorm.Expr("profile_version + ?", 1)
	}
	if err := DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&User{}).Where("id = ?", user.Id).Updates(updates).Error; err != nil {
			return err
		}
		if bindingType == ExternalIdentityProviderTelegram {
			return ReleaseExternalIdentityWithTx(tx, ExternalIdentityProviderTelegram, user.Id)
		}
		return nil
	}); err != nil {
		return err
	}

	if err := DB.Where("id = ?", user.Id).First(user).Error; err != nil {
		return err
	}

	return updateUserCache(*user)
}

func (user *User) Delete() (int64, error) {
	return user.delete(nil)
}

func DeleteUserForSession(identity AuthSessionIdentity) (int64, error) {
	user := User{Id: identity.UserID}
	return user.delete(&identity)
}

func (user *User) delete(identity *AuthSessionIdentity) (int64, error) {
	if user.Id == 0 {
		return 0, common.NewMessage("ID is empty!")
	}
	var nextAuthVersion int64
	var revokedAccessTokens int64
	if err := DB.Transaction(func(tx *gorm.DB) error {
		if identity != nil {
			if err := ValidateAuthSessionWithTx(tx, *identity); err != nil {
				return err
			}
			var role int
			if err := tx.Model(&User{}).Where("id = ?", user.Id).Select("role").Scan(&role).Error; err != nil {
				return err
			}
			if role == common.RoleRootUser {
				return ErrCannotDeleteRootUser
			}
		}
		var err error
		nextAuthVersion, err = IncrementUserAuthVersionWithTx(tx, user.Id)
		if err != nil {
			return err
		}
		revokedAccessTokens, err = DeleteUserAccessTokensWithTx(tx, user.Id)
		if err != nil {
			return err
		}
		return tx.Delete(user).Error
	}); err != nil {
		return 0, err
	}
	if err := publishCommittedUserAuthVersion(user.Id, nextAuthVersion); err != nil {
		return revokedAccessTokens, err
	}
	if _, err := RevokeAllUserSessions(user.Id, "user_deleted"); err != nil {
		return revokedAccessTokens, err
	}
	return revokedAccessTokens, invalidateUserCache(user.Id)
}

func (user *User) HardDelete() (int64, error) {
	if user.Id == 0 {
		return 0, common.NewMessage("ID is empty!")
	}
	var tokens []Token
	var deletedAuthVersion int64
	var revokedAccessTokens int64
	err := DB.Transaction(func(tx *gorm.DB) error {
		var err error
		deletedAuthVersion, err = IncrementUserAuthVersionWithTx(tx, user.Id)
		if err != nil {
			return err
		}
		revokedAccessTokens, err = DeleteUserAccessTokensWithTx(tx, user.Id)
		if err != nil {
			return err
		}
		if common.RedisEnabled {
			if err := tx.Unscoped().Select("id", commonKeyCol).Where("user_id = ?", user.Id).Find(&tokens).Error; err != nil {
				return err
			}
		}
		if err := deleteUserAuthenticationData(tx, user.Id); err != nil {
			return err
		}
		return tx.Unscoped().Delete(user).Error
	})
	if err != nil {
		return 0, err
	}
	if err := publishCommittedUserAuthVersion(user.Id, deletedAuthVersion); err != nil {
		common.SysError(common.LogText("failed to publish auth tombstone after hard deleting user %d: %v", user.Id, err))
	}
	if err := invalidateTokensCache(tokens); err != nil {
		common.SysError(common.LogText("failed to invalidate token cache after hard deleting user %d: %v", user.Id, err))
	}
	if err := invalidateUserCache(user.Id); err != nil {
		common.SysError(common.LogText("failed to invalidate user cache after hard deleting user %d: %v", user.Id, err))
	}
	return revokedAccessTokens, nil
}

func deleteUserAuthenticationData(tx *gorm.DB, userId int) error {
	if err := releaseAllExternalIdentitiesWithTx(tx, userId); err != nil {
		return err
	}
	for _, authenticationData := range []any{
		&UserChannelExclusion{},
		&TwoFABackupCode{},
		&TwoFA{},
		&UserSession{},
		&UserLoginProtection{},
		&AuthFlow{},
		&PasskeyCredential{},
		&Token{},
	} {
		if err := tx.Unscoped().Where("user_id = ?", userId).Delete(authenticationData).Error; err != nil {
			return err
		}
	}
	if err := tx.Unscoped().Where("ptype = ? AND v0 = ?", "p", fmt.Sprintf("user:%d", userId)).Delete(&CasbinRule{}).Error; err != nil {
		return err
	}
	if err := tx.Unscoped().Where("creator_user_id = ?", userId).Delete(&ChannelCreator{}).Error; err != nil {
		return err
	}
	return deleteUserOAuthBindingsByUserId(tx, userId)
}

// ValidateAndFill check password & user status
func (user *User) ValidateAndFill() (err error) {
	// When querying with struct, GORM will only query with non-zero fields,
	// that means if your field's value is 0, '', false or other zero values,
	// it won't be used to build query conditions
	password := user.Password
	username := strings.TrimSpace(user.Username)
	if username == "" || password == "" {
		return ErrUserEmptyCredentials
	}
	// Preserve username lookup semantics; email must identify one exact account.
	err = DB.Where("username = ?", username).First(user).Error
	if errors.Is(err, gorm.ErrRecordNotFound) && strings.Contains(username, "@") {
		user.Email = username
		err = user.FillUserByEmail()
	}
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) || errors.Is(err, ErrEmailNotFound) || errors.Is(err, ErrEmailAmbiguous) {
			return ErrInvalidCredentials
		}
		return fmt.Errorf("%w: %v", ErrDatabase, err)
	}
	if user.Password == "" {
		return ErrInvalidCredentials
	}
	okay := common.ValidatePasswordAndHash(password, user.Password)
	if user.Status != common.UserStatusEnabled {
		return ErrInvalidCredentials
	}
	if !okay {
		return ErrPasswordMismatch
	}
	return nil
}

func (user *User) FillUserById() error {
	if user.Id == 0 {
		return common.NewMessage("ID is empty!")
	}
	DB.Where(User{Id: user.Id}).First(user)
	return nil
}

func (user *User) FillUserByEmail() error {
	if user.Email == "" {
		return common.NewMessage("Email is empty!")
	}
	matched, err := GetUniqueUserByEmail(user.Email)
	if err != nil {
		return err
	}
	*user = *matched
	return nil
}

func (user *User) FillUserByGitHubId() error {
	if user.GitHubId == "" {
		return common.NewMessage("GitHub ID is empty!")
	}
	DB.Where(User{GitHubId: user.GitHubId}).First(user)
	return nil
}

func (user *User) FillUserByDiscordId() error {
	if user.DiscordId == "" {
		return common.NewMessage("Discord ID is empty!")
	}
	DB.Where(User{DiscordId: user.DiscordId}).First(user)
	return nil
}

func (user *User) FillUserByOidcId() error {
	if user.OidcId == "" {
		return common.NewMessage("OIDC ID is empty!")
	}
	DB.Where(User{OidcId: user.OidcId}).First(user)
	return nil
}

func (user *User) FillUserByWeChatId() error {
	if user.WeChatId == "" {
		return common.NewMessage("WeChat ID is empty!")
	}
	DB.Where(User{WeChatId: user.WeChatId}).First(user)
	return nil
}

func (user *User) FillUserByTelegramId() error {
	if user.TelegramId == "" {
		return common.NewMessage("Telegram ID is empty!")
	}
	err := DB.Where(User{TelegramId: user.TelegramId}).First(user).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return common.NewMessage("This Telegram account is not linked. Sign in using another method and link it first.")
	}
	return nil
}

func IsEmailAlreadyTaken(email string) bool {
	count, err := CountUsersByEmail(email)
	return err == nil && count > 0
}

func GetUniqueUserByEmail(email string) (*User, error) {
	email = NormalizeEmail(email)
	if email == "" {
		return nil, ErrEmailNotFound
	}
	var candidates []User
	if err := DB.Where("LOWER(email) = ?", email).Find(&candidates).Error; err != nil {
		return nil, err
	}
	// Compare normalized emails in Go so accent-insensitive database collations
	// (such as MySQL's utf8mb4_0900_ai_ci) cannot match look-alike addresses.
	var matched *User
	for i := range candidates {
		if NormalizeEmail(candidates[i].Email) != email {
			continue
		}
		if matched != nil {
			return nil, ErrEmailAmbiguous
		}
		matched = &candidates[i]
	}
	if matched == nil {
		return nil, ErrEmailNotFound
	}
	return matched, nil
}

func IsWeChatIdAlreadyTaken(wechatId string) bool {
	return DB.Unscoped().Where("wechat_id = ?", wechatId).Find(&User{}).RowsAffected == 1
}

func IsGitHubIdAlreadyTaken(githubId string) bool {
	return DB.Unscoped().Where("github_id = ?", githubId).Find(&User{}).RowsAffected == 1
}

func IsDiscordIdAlreadyTaken(discordId string) bool {
	return DB.Unscoped().Where("discord_id = ?", discordId).Find(&User{}).RowsAffected == 1
}

func IsOidcIdAlreadyTaken(oidcId string) bool {
	return DB.Where("oidc_id = ?", oidcId).Find(&User{}).RowsAffected == 1
}

func IsTelegramIdAlreadyTaken(telegramId string) bool {
	return DB.Unscoped().Where("telegram_id = ?", telegramId).Find(&User{}).RowsAffected == 1
}

func ResetUserPasswordByEmail(email string, password string) error {
	_, err := ResetUserPasswordByEmailWithOutcome(email, password)
	return err
}

// The outcome records a committed password change even if cache/session
// cleanup later fails. Existing callers retain their original error semantics.
func ResetUserPasswordByEmailWithOutcome(email, password string) (bool, error) {
	identity, err := ResetUserPasswordByEmailWithIdentity(email, password)
	return identity != nil, err
}

func ResetUserPasswordByEmailWithIdentity(email string, password string) (*AuditIdentity, error) {
	var identity AuditIdentity
	email = NormalizeEmail(email)
	if email == "" || password == "" {
		return nil, common.NewMessage("Email or password is empty!")
	}
	user, err := GetUniqueUserByEmail(email)
	if err != nil {
		return nil, err
	}
	hashedPassword, err := common.HashAccountPassword(password)
	if err != nil {
		return nil, err
	}
	if err = DB.Transaction(func(tx *gorm.DB) error {
		var current User
		if err := lockForUpdate(tx).Select("id", "role", "auth_version", "email").Where("id = ?", user.Id).Take(&current).Error; err != nil {
			return err
		}
		if NormalizeEmail(current.Email) != email {
			return ErrEmailNotFound
		}
		identity = AuditIdentity{ActorID: current.Id, Role: current.Role, AuthVersion: current.AuthVersion, AuthMethod: "recovery"}
		var err error
		if identity.EffectiveVersion, err = IncrementUserAuthVersionWithTx(tx, user.Id); err != nil {
			return err
		}
		return tx.Model(&User{}).Where("id = ?", user.Id).Update("password", hashedPassword).Error
	}); err != nil {
		return nil, err
	}
	if err := PublishUserAuthCache(user.Id); err != nil {
		return &identity, err
	}
	_, err = RevokeAllUserSessions(user.Id, "password_reset")
	return &identity, err
}

func IsAdmin(userId int) bool {
	if userId == 0 {
		return false
	}
	var user User
	err := DB.Where("id = ?", userId).Select("role").Find(&user).Error
	if err != nil {
		common.SysLog(common.LogText("no such user %s", err.Error()))
		return false
	}
	return user.Role >= common.RoleAdminUser
}

// ValidateAccessToken resolves a legacy plaintext access token. After the
// transition deadline it rejects every value without querying the database.
//
// Deprecated: 旧版面板访问令牌，仅在升级后的过渡期内使用；删除 users.access_token 列时一并移除。
func ValidateAccessToken(token string) (*User, error) {
	if token == "" {
		return nil, nil
	}
	if LegacyAccessTokensRetired(common.GetTimestamp()) {
		return nil, ErrLegacyAccessTokenRetired
	}
	token = strings.Replace(token, "Bearer ", "", 1)
	user := &User{}
	err := DB.Where("access_token = ?", token).First(user).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("%w: %v", ErrDatabase, err)
	}
	return user, nil
}

// GetUserQuota gets quota from Redis first, falls back to DB if needed
func GetUserQuota(id int, fromDB bool) (quota int, err error) {
	if !fromDB && common.RedisEnabled {
		return getUserQuotaCache(id)
	}
	err = DB.Model(&User{}).Where("id = ?", id).Select("quota").Find(&quota).Error
	if err != nil {
		return 0, err
	}

	return quota, nil
}

func GetUserUsedQuota(id int) (quota int, err error) {
	err = DB.Model(&User{}).Where("id = ?", id).Select("used_quota").Find(&quota).Error
	return quota, err
}

// inviterIdCache 缓存 userId → inviterId 映射。
// inviter_id 几乎不变（仅管理员分配客户时修改），适合长期缓存。
// 值为 0 也缓存（表示无邀请人），避免重复查库。
// 使用带 TTL 的 map 而非 sync.Map，保证集群部署时其他实例也能自动刷新。
var (
	inviterIdCache     = make(map[int]*inviterCacheEntry)
	inviterIdCacheLock sync.RWMutex
)

type inviterCacheEntry struct {
	inviterId int
	expiresAt time.Time
}

func GetUserInviterIdWithError(userId int) (int, error) {
	return GetUserInviterIdWithContext(context.Background(), userId)
}

func GetUserInviterIdWithContext(ctx context.Context, userId int) (int, error) {
	inviterIdCacheLock.RLock()
	if entry, ok := inviterIdCache[userId]; ok && time.Now().Before(entry.expiresAt) {
		inviterIdCacheLock.RUnlock()
		return entry.inviterId, nil
	}
	inviterIdCacheLock.RUnlock()

	var inviterId int
	err := DB.WithContext(ctx).Model(&User{}).Where("id = ?", userId).Select("inviter_id").Scan(&inviterId).Error
	if err == nil {
		inviterIdCacheLock.Lock()
		inviterIdCache[userId] = &inviterCacheEntry{inviterId: inviterId, expiresAt: time.Now().Add(operation_setting.GetLedgerPipelineSetting().GetJitteredCacheTTL(operation_setting.CacheIdxInviterId))}
		inviterIdCacheLock.Unlock()
	}
	return inviterId, err
}

// GetUserInviterId 返回指定用户的邀请人 ID，无邀请人返回 0。
func GetUserInviterId(userId int) int {
	inviterId, err := GetUserInviterIdWithError(userId)
	if err != nil {
		common.SysLog(fmt.Sprintf("failed to get inviter id: user_id=%d, error=%v", userId, err))
	}
	return inviterId
}

// InvalidateInviterIdCache 清除指定用户的邀请人缓存。在修改 inviter_id 后调用。
func InvalidateInviterIdCache(userId int) {
	inviterIdCacheLock.Lock()
	delete(inviterIdCache, userId)
	inviterIdCacheLock.Unlock()
}

// IsMutualInvitation reports whether userId and inviterId invite each other.
// It is used as a guard for employee/customer binding and commission settlement.
func IsMutualInvitation(userId, inviterId int) (bool, error) {
	return IsMutualInvitationWithContext(context.Background(), userId, inviterId)
}

func IsMutualInvitationWithContext(ctx context.Context, userId, inviterId int) (bool, error) {
	if userId <= 0 || inviterId <= 0 || userId == inviterId {
		return false, nil
	}
	reverseInviterId, err := GetUserInviterIdWithContext(ctx, inviterId)
	if err != nil {
		return false, err
	}
	return reverseInviterId == userId, nil
}

// UpdateUserInviterId 修改指定用户的 inviter_id 字段。
func UpdateUserInviterId(userId, inviterId int) error {
	err := DB.Model(&User{}).Where("id = ?", userId).Update("inviter_id", inviterId).Error
	if err == nil {
		InvalidateInviterIdCache(userId)
	}
	return err
}

func GetUserEmail(id int) (email string, err error) {
	err = DB.Model(&User{}).Where("id = ?", id).Select("email").Find(&email).Error
	return email, err
}

// GetUserGroup gets group from Redis first, falls back to DB if needed
func GetUserGroup(id int, fromDB bool) (group string, err error) {
	defer func() {
		// Update Redis cache asynchronously on successful DB read
		if shouldUpdateRedis(fromDB, err) {
			gopool.Go(func() {
				if err := RefreshUserGroupCache(id); err != nil {
					common.SysLog(common.LogText("failed to update user group cache: %s", err.Error()))
				}
			})
		}
	}()
	if !fromDB && common.RedisEnabled {
		group, err := getUserGroupCache(id)
		if err == nil {
			return group, nil
		}
		// Don't return error - fall through to DB
	}
	fromDB = true
	err = DB.Model(&User{}).Where("id = ?", id).Select(commonGroupCol).Find(&group).Error
	if err != nil {
		return "", err
	}

	return group, nil
}

// GetUserSetting gets setting from Redis first, falls back to DB if needed
func GetUserSetting(id int, fromDB bool) (settingMap dto.UserSetting, err error) {
	var row userCacheFieldRow
	defer func() {
		// Update Redis cache asynchronously on successful DB read
		if shouldUpdateRedis(fromDB, err) {
			refreshUserCacheFieldAsync(id, "Setting", row)
		}
	}()
	if !fromDB && common.RedisEnabled {
		setting, err := getUserSettingCache(id)
		if err == nil {
			return setting, nil
		}
		// Don't return error - fall through to DB
	}
	fromDB = true
	// can be nil setting
	row, err = readUserCacheField(id, "setting")
	if err != nil {
		return settingMap, err
	}
	userBase := &UserBase{
		Setting: row.FieldValue.String,
	}
	return userBase.GetSetting(), nil
}

// userCacheFieldRow is one cached column read together with the versions that
// fence writing it back into the user hash.
type userCacheFieldRow struct {
	Id             int
	FieldValue     sql.NullString
	AuthVersion    int64
	ProfileVersion int64
}

// readUserCacheField reads column (a plain, non-reserved column name) and the
// fence versions in one query, so the value can never be older than the
// versions it is written back with. A missing user yields a zero row.
func readUserCacheField(id int, column string) (userCacheFieldRow, error) {
	var row userCacheFieldRow
	err := DB.Model(&User{}).Where("id = ?", id).
		Select("id", column+" AS field_value", "auth_version", "profile_version").
		Limit(1).Scan(&row).Error
	return row, err
}

// refreshUserCacheFieldAsync writes a DB-read field into the existing user
// hash off the caller's goroutine. Missing users are skipped.
func refreshUserCacheFieldAsync(id int, field string, row userCacheFieldRow) {
	if row.Id == 0 || !common.RedisEnabled {
		return
	}
	gopool.Go(func() {
		if err := updateUserCacheFieldAtVersion(id, field, row.FieldValue.String, row.AuthVersion, row.ProfileVersion); err != nil {
			common.SysLog("failed to refresh user " + field + " cache: " + err.Error())
		}
	})
}

func IncreaseUserQuota(id int, quota int, db bool) (err error) {
	if quota < 0 {
		return errors.New("quota cannot be negative")
	}
	if err := common.ValidateWalletQuota(quota); err != nil {
		return err
	}
	if !db && common.BatchUpdateEnabled {
		addNewRecord(BatchUpdateTypeUserQuota, id, quota)
		if cacheErr := cacheIncrUserQuota(id, int64(quota)); cacheErr != nil {
			common.SysLog(common.LogText("failed to increase user quota: %s", cacheErr.Error()))
		}
		return nil
	}
	if err := increaseUserQuota(id, quota); err != nil {
		return err
	}
	if cacheErr := cacheIncrUserQuota(id, int64(quota)); cacheErr != nil {
		common.SysLog(common.LogText("failed to increase user quota: %s", cacheErr.Error()))
	}
	return nil
}

func increaseUserQuota(id int, quota int) (err error) {
	result := DB.Model(&User{}).
		Where("id = ? AND quota <= ?", id, common.MaxWalletQuota-quota).
		Update("quota", gorm.Expr("quota + ?", quota))
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 1 {
		return nil
	}
	var count int64
	if err := DB.Model(&User{}).Where("id = ?", id).Count(&count).Error; err != nil {
		return err
	}
	if count == 0 {
		return gorm.ErrRecordNotFound
	}
	return ErrWalletQuotaLimitExceeded
}

func DecreaseUserQuota(id int, quota int, db bool) (err error) {
	if quota < 0 {
		return errors.New("quota cannot be negative")
	}
	if !db && common.BatchUpdateEnabled {
		addNewRecord(BatchUpdateTypeUserQuota, id, -quota)
		if cacheErr := cacheDecrUserQuota(id, int64(quota)); cacheErr != nil {
			common.SysLog(common.LogText("failed to decrease user quota: %s", cacheErr.Error()))
		}
		return nil
	}
	if err := decreaseUserQuota(id, quota); err != nil {
		return err
	}
	if cacheErr := cacheDecrUserQuota(id, int64(quota)); cacheErr != nil {
		common.SysLog(common.LogText("failed to decrease user quota: %s", cacheErr.Error()))
	}
	return nil
}

func decreaseUserQuota(id int, quota int) (err error) {
	err = DB.Model(&User{}).Where("id = ?", id).Update("quota", gorm.Expr("quota - ?", quota)).Error
	if err != nil {
		return err
	}
	return err
}

func DeltaUpdateUserQuota(id int, delta int) (err error) {
	if delta == 0 {
		return nil
	}
	if delta > 0 {
		return IncreaseUserQuota(id, delta, false)
	} else {
		return DecreaseUserQuota(id, -delta, false)
	}
}

//func GetRootUserEmail() (email string) {
//	DB.Model(&User{}).Where("role = ?", common.RoleRootUser).Select("email").Find(&email)
//	return email
//}

func UpdateUserLastLoginAt(id int) {
	if err := DB.Model(&User{}).Where("id = ?", id).Update("last_login_at", common.GetTimestamp()).Error; err != nil {
		common.SysLog(common.LogText("failed to update user last_login_at: %s", err.Error()))
	}
}

func UpdateUserUsedQuotaAndRequestCount(id int, quota int) {
	if common.BatchUpdateEnabled {
		addNewRecord(BatchUpdateTypeUsedQuota, id, quota)
		addNewRecord(BatchUpdateTypeRequestCount, id, 1)
		return
	}
	updateUserUsedQuotaAndRequestCount(id, quota, 1)
}

// UpdateUserUsedQuota adjusts accumulated usage by a signed delta without
// counting a request (refunds and settlement corrections of an already counted
// request).
func UpdateUserUsedQuota(id int, quota int) {
	if quota == 0 {
		return
	}
	if common.BatchUpdateEnabled {
		addNewRecord(BatchUpdateTypeUsedQuota, id, quota)
		return
	}
	if err := DB.Model(&User{}).Where("id = ?", id).Update("used_quota", gorm.Expr("used_quota + ?", quota)).Error; err != nil {
		queueRejectedQuotaUpdate(BatchUpdateTypeUsedQuota, id, quota, err)
		common.SysLog(common.LogText("failed to update user used quota: %s", err.Error()))
	}
}

func updateUserUsedQuotaAndRequestCount(id int, quota int, count int) {
	err := DB.Model(&User{}).Where("id = ?", id).Updates(
		map[string]any{
			"used_quota":    gorm.Expr("used_quota + ?", quota),
			"request_count": gorm.Expr("request_count + ?", count),
		},
	).Error
	if err != nil {
		if queueRejectedQuotaUpdate(BatchUpdateTypeUsedQuota, id, quota, err) {
			addNewRecord(BatchUpdateTypeRequestCount, id, count)
		}
		common.SysLog(common.LogText("failed to update user used quota and request count: %s", err.Error()))
		return
	}

	//// 更新缓存
	//if err := invalidateUserCache(id); err != nil {
	//	common.SysError("failed to invalidate user cache: " + err.Error())
	//}
}

func updateUserQuotaUsedQuotaAndRequestCount(id int, quota int, usedQuota int, requestCount int) {
	if quota == 0 && usedQuota == 0 && requestCount == 0 {
		return
	}

	err := DB.Model(&User{}).Where("id = ?", id).Updates(
		map[string]any{
			"quota":         gorm.Expr("quota + ?", quota),
			"used_quota":    gorm.Expr("used_quota + ?", usedQuota),
			"request_count": gorm.Expr("request_count + ?", requestCount),
		},
	).Error
	if err != nil {
		common.SysLog(common.LogText("failed to batch update user quota, used quota and request count: %s", err.Error()))
	}
}

// GetUsernameById gets username from Redis first, falls back to DB if needed
func GetUsernameById(id int, fromDB bool) (username string, err error) {
	var row userCacheFieldRow
	defer func() {
		// Update Redis cache asynchronously on successful DB read
		if shouldUpdateRedis(fromDB, err) {
			refreshUserCacheFieldAsync(id, "Username", row)
		}
	}()
	if !fromDB && common.RedisEnabled {
		username, err := getUserNameCache(id)
		if err == nil {
			return username, nil
		}
		// Don't return error - fall through to DB
	}
	fromDB = true
	row, err = readUserCacheField(id, "username")
	if err != nil {
		return "", err
	}

	return row.FieldValue.String, nil
}

func IsLinuxDOIdAlreadyTaken(linuxDOId string) bool {
	var user User
	err := DB.Unscoped().Where("linux_do_id = ?", linuxDOId).First(&user).Error
	return !errors.Is(err, gorm.ErrRecordNotFound)
}

func (user *User) FillUserByLinuxDOId() error {
	if user.LinuxDOId == "" {
		return errors.New("linux do id is empty")
	}
	err := DB.Where("linux_do_id = ?", user.LinuxDOId).First(user).Error
	return err
}

func RootUserExists() bool {
	var user User
	err := DB.Where("role = ?", common.RoleRootUser).First(&user).Error
	if err != nil {
		return false
	}
	return true
}
