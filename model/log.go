package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/types"

	"github.com/gin-gonic/gin"

	"gorm.io/gorm"
)

func applyExplicitLogTextFilter(tx *gorm.DB, column string, value string) (*gorm.DB, error) {
	if value == "" {
		return tx, nil
	}
	if strings.Contains(value, "%") {
		condition, pattern, err := buildLogLikeCondition(column, value)
		if err != nil {
			return nil, err
		}
		return tx.Where(condition, pattern), nil
	}
	return tx.Where(column+" = ?", value), nil
}

func buildLogLikeCondition(column string, value string) (string, string, error) {
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		pattern, err := sanitizeClickHouseLikePattern(value)
		if err != nil {
			return "", "", err
		}
		return column + " LIKE ?", pattern, nil
	}

	pattern, err := sanitizeLikePattern(value)
	if err != nil {
		return "", "", err
	}
	return column + " LIKE ? ESCAPE '!'", pattern, nil
}

func sanitizeClickHouseLikePattern(input string) (string, error) {
	input = strings.ReplaceAll(input, `\`, `\\`)
	input = strings.ReplaceAll(input, `_`, `\_`)

	if err := validateLikePattern(input); err != nil {
		return "", err
	}
	return input, nil
}

type Log struct {
	Id                int    `json:"id" gorm:"index:idx_created_at_id,priority:2;index:idx_user_id_id,priority:2;index:idx_log_export_user_time,priority:3;index:idx_cleanup_created_id,priority:3"`
	UserId            int    `json:"user_id" gorm:"index;index:idx_user_id_id,priority:1;index:idx_log_export_user_time,priority:1"`
	CreatedAt         int64  `json:"created_at" gorm:"bigint;index:idx_created_at_id,priority:1;index:idx_created_at_type;index:idx_log_export_user_time,priority:2;index:idx_cleanup_created_id,priority:2"`
	Type              int    `json:"type" gorm:"index:idx_created_at_type;index:idx_cleanup_created_id,priority:1"`
	Content           string `json:"content"`
	ReplacedContent   string `json:"replaced_content,omitempty" gorm:"-"`
	Username          string `json:"username" gorm:"index;index:index_username_model_name,priority:2;default:''"`
	TokenName         string `json:"token_name" gorm:"index;default:''"`
	ModelName         string `json:"model_name" gorm:"index;index:index_username_model_name,priority:1;default:''"`
	Quota             int    `json:"quota" gorm:"default:0"`
	PromptTokens      int    `json:"prompt_tokens" gorm:"default:0"`
	CompletionTokens  int    `json:"completion_tokens" gorm:"default:0"`
	UseTime           int    `json:"use_time" gorm:"default:0"`
	IsStream          bool   `json:"is_stream"`
	ChannelId         int    `json:"channel" gorm:"index"`
	ChannelName       string `json:"channel_name" gorm:"->"`
	TokenId           int    `json:"token_id" gorm:"default:0;index"`
	Group             string `json:"group" gorm:"index"`
	Ip                string `json:"ip" gorm:"index;default:''"`
	RequestId         string `json:"request_id,omitempty" gorm:"type:varchar(64);index:idx_logs_request_id;default:''"`
	UpstreamRequestId string `json:"upstream_request_id,omitempty" gorm:"type:varchar(128);index:idx_logs_upstream_request_id;default:''"`
	Other             string `json:"other"`
}

// don't use iota, avoid change log type value
const (
	LogTypeUnknown = 0
	LogTypeTopup   = 1
	LogTypeConsume = 2
	LogTypeManage  = 3
	LogTypeSystem  = 4
	LogTypeError   = 5
	LogTypeRefund  = 6
	LogTypeLogin   = 7
)

func ensureLogRequestId(log *Log) {
	if log != nil && log.RequestId == "" {
		log.RequestId = common.NewRequestId()
	}
}

func createLog(log *Log) error {
	ensureLogRequestId(log)
	if err := LOG_DB.Create(log).Error; err != nil {
		return err
	}
	if log.Type == LogTypeConsume || log.Type == LogTypeError {
		QueueSecurityRelayIP(log.UserId, log.Ip, log.CreatedAt)
	}
	return nil
}

func clickHouseLogOrder(prefix string) string {
	return prefix + "created_at desc, " + prefix + "request_id desc"
}

func assignDisplayLogIds(logs []*Log, startIdx int) {
	for i := range logs {
		logs[i].Id = startIdx + i + 1
	}
}

// formatUserLogs 生成日志所有者可见的视图：other 按上游的用户可见性裁剪（admin/root/audit 信息与
// channel_id/channel_name/channel_type/reject_reason 等历史敏感键一律去掉），再按错误提示配置改写。
// 参数 logs：待原地更新的日志切片；startIdx：当前页起始序号，用于生成展示用日志编号。
func formatUserLogs(logs []*Log, startIdx int) {
	masking := operation_setting.RelayErrorDisplayEnabled()
	// The built-in fallback text follows the user's language. All logs here
	// belong to one user; resolved once, on the first log that is checked.
	lang, langLoaded := "", false
	langOf := func(userId int) string {
		if !langLoaded {
			lang, langLoaded = userLogLanguage(userId), true
		}
		return lang
	}
	for i := range logs {
		logs[i].ChannelName = ""
		// Read before the projection removes admin_info, where it is kept.
		var streamInput *operation_setting.RelayErrorInput
		var group string
		if masking {
			streamInput = storedStreamTerminalInput(logs[i])
			group = storedRelayErrorGroup(logs[i])
		}
		logs[i].Other = formatLogOtherJSON(logs[i].Other, logOtherVisibilityUser)
		if masking {
			maskProjectedLogForUser(logs[i], streamInput, group, langOf)
		}
		logs[i].redactPublicErrors()
	}
	assignDisplayLogIds(logs, startIdx)
}

// maskProjectedLogForUser applies the relay error display configuration to one
// log that has already been projected for its owner. streamInput is the
// terminal-frame input a stream-failure error log recorded
// (storedStreamTerminalInput, read from the log before projection; nil when it
// has none). other is re-encoded only when a value in it was rewritten, and
// then only that value changes: the others keep their raw JSON.
func maskProjectedLogForUser(log *Log, streamInput *operation_setting.RelayErrorInput, group string, langOf func(userId int) string) {
	if log.Type != LogTypeError && !strings.Contains(log.Other, `"stream_status"`) {
		return
	}
	fields := parseLogOtherFields(log.Other)
	changed := false
	if log.Type == LogTypeError {
		changed = maskErrorLogForUser(log, fields, streamInput, group, langOf)
	} else {
		changed = maskStreamStatusForUser(fields, log.UserId, group, langOf)
	}
	if changed {
		log.Other = fields.encode()
	}
}

// FormatAdminLogs removes root-only diagnostics while retaining operational
// admin_info. Root callers must not pass their results through this formatter.
func FormatAdminLogs(logs []*Log) {
	attachMatchedErrorReplacements(logs)
	for i := range logs {
		logs[i].formatForViewer(logOtherVisibilityAdmin)
	}
}

// FormatRootLogs normalizes legacy metadata into the current scoped shape
// without removing root-only diagnostics.
func FormatRootLogs(logs []*Log) {
	attachMatchedErrorReplacements(logs)
	for i := range logs {
		logs[i].formatForViewer(logOtherVisibilityRoot)
	}
}

func (log *Log) formatForViewer(visibility logOtherVisibility) {
	log.Other = formatLogOtherJSON(log.Other, visibility)
	log.redactPublicErrors()
}

func (log *Log) redactPublicErrors() {
	if log.Type == LogTypeError || log.Type == LogTypeRefund {
		log.Content = common.PublicErrorText(log.Content)
	}
	log.Other = common.PublicErrorFieldsJSON(log.Other)
}

func GetLogByTokenId(tokenId int) (logs []*Log, err error) {
	return GetLogByTokenIdWithContext(context.Background(), tokenId)
}

func GetLogByTokenIdWithContext(ctx context.Context, tokenId int) (logs []*Log, err error) {
	ctx, cancel := logQueryContext(ctx)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	order := "id desc"
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		order = clickHouseLogOrder("")
	}
	err = LOG_DB.WithContext(ctx).Model(&Log{}).Where("token_id = ?", tokenId).Order(order).Limit(common.MaxRecentItems).Find(&logs).Error
	formatUserLogs(logs, 0)
	return logs, err
}

const (
	MaxTokenLogRequestIDs      = 50
	MaxTokenLogRequestIDLength = 64
)

// tokenLogsByRequestIDsQuery intentionally omits DB-side ORDER BY so PostgreSQL
// uses idx_logs_request_id (~2ms) instead of reverse-scanning idx_created_at_type (~40s).
func tokenLogsByRequestIDsQuery(db *gorm.DB, tokenId int, requestIDs []string, logType int) *gorm.DB {
	tx := db.Model(&Log{}).Where("request_id IN ? AND token_id = ?", requestIDs, tokenId)
	if logType != LogTypeUnknown {
		tx = tx.Where("type = ?", logType)
	}
	return tx.Limit(len(requestIDs) * 4)
}

func GetLogByTokenIdAndRequestIdsWithContext(ctx context.Context, tokenId int, requestIDs []string, logType int) ([]*Log, error) {
	if len(requestIDs) == 0 {
		return []*Log{}, nil
	}
	ctx, cancel := logQueryContext(ctx)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var logs []*Log
	if err := tokenLogsByRequestIDsQuery(LOG_DB.WithContext(ctx), tokenId, requestIDs, logType).Find(&logs).Error; err != nil {
		return nil, err
	}
	slices.SortFunc(logs, func(a, b *Log) int {
		if a.CreatedAt != b.CreatedAt {
			if a.CreatedAt > b.CreatedAt {
				return -1
			}
			return 1
		}
		if a.Id > b.Id {
			return -1
		}
		if a.Id < b.Id {
			return 1
		}
		return 0
	})
	formatUserLogs(logs, 0)
	if logs == nil {
		return []*Log{}, nil
	}
	return logs, nil
}

// logTraceMaxDuplicates bounds how many rows sharing one request ID are read.
// Request IDs are expected to be unique; this only caps legacy duplicates.
const logTraceMaxDuplicates = 50

// logTraceByRequestIdQuery 不在数据库端排序：PostgreSQL 面对
// `WHERE request_id = ? ORDER BY created_at DESC LIMIT 1` 会倒序扫描 idx_created_at_type
// 并逐行过滤（240 万行实测约 40s），而不走 idx_logs_request_id（约 2ms）。
func logTraceByRequestIdQuery(db *gorm.DB, requestId string) *gorm.DB {
	return db.Model(&Log{}).
		Select("id, request_id, upstream_request_id, channel_id, type, other, created_at").
		Where("request_id = ?", requestId).
		Limit(logTraceMaxDuplicates)
}

// GetLogTraceByRequestId returns only the trusted routing fields needed to
// resolve an administrator-initiated upstream log lookup. A retried request
// has one row per failed attempt plus its final row; the trace must resolve to
// the final attempt: newest created_at, then the consume row, then id.
//
// Id order alone does not follow response order: under backlog the async
// pipeline flushes consume logs before error logs, and retry-buffer and
// fallback-replay inserts land late too, so an earlier attempt's error log can
// get a higher id than the final consume log within the same second. Only the
// final attempt writes a consume log, so it wins such a tie. Rows written after
// that consume log (a relay-timeout error log for the same attempt, a
// violation-fee consume log) carry the same channel, so either choice routes
// the lookup to the right upstream.
func GetLogTraceByRequestId(requestId string) (*Log, error) {
	var rows []Log
	if err := logTraceByRequestIdQuery(LOG_DB, requestId).Find(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	latest := rows[0]
	for _, row := range rows[1:] {
		if logTraceNewer(row, latest) {
			latest = row
		}
	}
	return &latest, nil
}

func logTraceNewer(a, b Log) bool {
	if a.CreatedAt != b.CreatedAt {
		return a.CreatedAt > b.CreatedAt
	}
	aConsume, bConsume := a.Type == LogTypeConsume, b.Type == LogTypeConsume
	if aConsume != bConsume {
		return aConsume
	}
	return a.Id > b.Id
}

func RecordLog(userId int, logType int, content *common.Message) {
	if logType == LogTypeConsume && !common.LogConsumeEnabled {
		return
	}
	username, _ := GetUsernameById(userId, false)
	other := NewLogOther()
	log := &Log{
		UserId:    userId,
		Username:  username,
		CreatedAt: common.GetTimestamp(),
		Type:      logType,
		Content:   other.setContent([]*common.Message{content}),
		Other:     other.JSONString(),
	}
	err := createLog(log)
	if err != nil {
		common.SysLog(common.LogText("failed to record log: %s", err.Error()))
	}
}

// RecordLogWithAdminInfo stores operator metadata under other.admin_info and
// an optional, user-visible operation descriptor under other.op for localization.
func RecordLogWithAdminInfo(userId int, logType int, content string, adminInfo *AuditAdminInfo, operation *AuditOperation, request ...*gin.Context) {
	if logType == LogTypeConsume && !common.LogConsumeEnabled {
		return
	}
	username, _ := GetUsernameById(userId, false)
	log := &Log{
		UserId:    userId,
		Username:  username,
		CreatedAt: common.GetTimestamp(),
		Type:      logType,
		Content:   content,
	}
	if logType == LogTypeManage {
		var c *gin.Context
		if len(request) > 0 {
			c = request[0]
		}
		actorRole := 0
		if c != nil {
			actorRole = c.GetInt("role")
		}
		RecordAuditLog(c, AuditLog{UserId: userId, Username: username, ActorRole: actorRole, Category: AuditCategoryOperation, Content: content, Other: AuditOther{AdminInfo: adminInfo, Op: operation}, Success: true})
		return
	}
	if len(request) > 0 && request[0] != nil {
		log.RequestId = request[0].GetString(common.RequestIdKey)
	}
	if adminInfo != nil || operation != nil {
		data, err := common.Marshal(AuditOther{AdminInfo: adminInfo, Op: operation})
		if err != nil {
			common.SysError(common.LogText("failed to encode log admin info: %s", err.Error()))
			return
		}
		log.Other = string(data)
	}
	if err := createLog(log); err != nil {
		common.SysLog(common.LogText("failed to record log: %s", err.Error()))
	}
}

// RecordLoginLog writes new login events to the independent audit table.
// username 由调用方传入（登录流程已持有用户对象），避免额外的数据库查询。
// content 为英文兜底文本（用于导出）；action+params 供前端本地化渲染。
// other 包含 login_method、user_agent 等结构化信息。
func RecordLoginLog(userId, actorRole int, username string, content string, ip string, action string, params map[string]any, other AuditOther, request ...*gin.Context) {
	other.Op = &AuditOperation{Action: action, Params: params}
	var c *gin.Context
	if len(request) > 0 {
		c = request[0]
	}
	RecordAuditLog(c, AuditLog{UserId: userId, Username: username, ActorRole: actorRole, Category: AuditCategoryLogin, Action: action, Content: content, Ip: ip, Other: other, Success: true})
}

// RecordOperationAuditLog writes new operation/security events to the audit table.
// logUserId 为日志归属者，管理审计日志应归属实际操作者；目标资源/用户放入
// action params。username 内部按 logUserId 查询。content 为英文兜底文本（供导出使用）。
// action+params 写入 Other.op，供前端本地化渲染（普通用户可见，不含敏感信息）。
// adminInfo 存放操作者身份（写入 Other.admin_info，普通用户查询时剥离）；
// auditInfo 存放路由/方法/结果等中间件兜底信息（写入 Other.audit_info，普通用户查询时剥离）。
func RecordOperationAuditLog(logUserId, actorRole int, content string, ip string, action string, params map[string]any, adminInfo *AuditAdminInfo, auditInfo *AuditRequestInfo, request ...*gin.Context) {
	username, _ := GetUsernameById(logUserId, false)
	other := AuditOther{
		Op:        &AuditOperation{Action: action, Params: params},
		AdminInfo: adminInfo,
		AuditInfo: auditInfo,
	}
	var c *gin.Context
	if len(request) > 0 {
		c = request[0]
	}
	category := AuditCategoryOperation
	if adminInfo == nil {
		category = AuditCategorySecurity
	}
	status, success := 200, true
	if auditInfo != nil {
		status = auditInfo.Status
		success = auditInfo.Success
	}
	RecordAuditLog(c, AuditLog{UserId: logUserId, Username: username, ActorRole: actorRole, Category: category, Action: action, Content: content, Ip: ip, Status: status, Success: success, Other: other})
}

func RecordTopupLog(userId int, content *common.Message, callerIp string, paymentMethod string, callbackPaymentMethod string) {
	username, _ := GetUsernameById(userId, false)
	other := NewLogOther()
	other.MergeAdmin(map[string]any{
		"server_ip":               common.GetIp(),
		"node_name":               common.NodeName,
		"caller_ip":               callerIp,
		"payment_method":          paymentMethod,
		"callback_payment_method": callbackPaymentMethod,
		"version":                 common.Version,
	})
	log := &Log{
		UserId:    userId,
		Username:  username,
		CreatedAt: common.GetTimestamp(),
		Type:      LogTypeTopup,
		Content:   other.setContent([]*common.Message{content}),
		Ip:        callerIp,
		Other:     other.JSONString(),
	}
	err := createLog(log)
	if err != nil {
		common.SysLog(common.LogText("failed to record topup log: %s", err.Error()))
	}
}

func RecordErrorLog(c *gin.Context, userId int, channelId int, modelName string, tokenName string, content string, tokenId int, useTimeSeconds int,
	isStream bool, group string, other *LogOther) {
	logger.LogInfo(c, common.LogText("record error log: userId=%d, channelId=%d, modelName=%s, tokenName=%s, content=%s", userId, channelId, modelName, tokenName, common.LocalLogPreview(content)))
	username := c.GetString("username")
	requestId := c.GetString(common.RequestIdKey)
	upstreamRequestId := c.GetString(common.UpstreamRequestIdKey)
	if other == nil {
		other = NewLogOther()
	}
	// Capture before enqueue: auto selection and the request context may change
	// before the worker persists the row. A terminal frame's snapshot wins.
	if _, exists := other.adminInfo[operation_setting.RelayErrorGroupKey]; !exists {
		other.SetAdmin(operation_setting.RelayErrorGroupKey, operation_setting.ResolveRelayErrorGroup(
			common.GetContextKeyString(c, constant.ContextKeyUsingGroup),
			common.GetContextKeyString(c, constant.ContextKeyAutoGroup),
		))
	}
	otherStr := other.JSONString()
	// Relay logs always capture the request IP, regardless of user settings.
	ip := ""
	if c.Request != nil {
		ip = c.ClientIP()
	}
	log := &Log{
		UserId:            userId,
		Username:          username,
		CreatedAt:         common.GetTimestamp(),
		Type:              LogTypeError,
		Content:           content,
		PromptTokens:      0,
		CompletionTokens:  0,
		TokenName:         tokenName,
		ModelName:         modelName,
		Quota:             0,
		ChannelId:         channelId,
		TokenId:           tokenId,
		UseTime:           useTimeSeconds,
		IsStream:          isStream,
		Group:             group,
		Ip:                ip,
		RequestId:         requestId,
		UpstreamRequestId: upstreamRequestId,
		Other:             otherStr,
	}
	_ = enqueueAsyncRelayLog(relayLogKindError, log, nil, nil)
}

// EnqueueConsumeLog builds and non-blockingly appends a consume log to the
// bounded relay-log buffer. continuation is executed by a fixed background
// worker after the INSERT has produced the existing logs.id.
func EnqueueConsumeLog(c *gin.Context, userId int, params RecordConsumeLogParams, accounting *RelayLogAccountingPayload) bool {
	if !common.LogConsumeEnabled {
		dispatchRelayLogContinuation(&relayLogEvent{Accounting: accounting}, 0)
		return true
	}
	logEntry := buildConsumeLog(c, userId, params)
	dataExport := common.DataExportEnabled
	var cacheReadTokens, cacheWriteTokens int
	if params.Other != nil {
		cacheReadTokens, _ = params.Other.public["cache_tokens"].(int)
		cacheWriteTokens, _ = params.Other.public["cache_write_tokens"].(int)
	}
	quotaData := QuotaDataLogParams{
		CacheReadTokens: int64(cacheReadTokens), CacheCreationTokens: int64(cacheWriteTokens),
		UserID: userId, Username: logEntry.Username, ModelName: params.ModelName, Quota: params.Quota,
		CreatedAt: logEntry.CreatedAt, TokenUsed: params.PromptTokens + params.CompletionTokens,
		UseGroup: params.Group, TokenID: params.TokenId, ChannelID: params.ChannelId, NodeName: common.NodeName,
	}
	var quotaDataPtr *QuotaDataLogParams
	if dataExport {
		quotaDataPtr = &quotaData
	}
	return enqueueAsyncRelayLog(relayLogKindConsume, logEntry, accounting, quotaDataPtr)
}

type RecordConsumeLogParams struct {
	ChannelId        int               `json:"channel_id"`
	PromptTokens     int               `json:"prompt_tokens"`
	CompletionTokens int               `json:"completion_tokens"`
	ModelName        string            `json:"model_name"`
	TokenName        string            `json:"token_name"`
	Quota            int               `json:"quota"`
	Content          []*common.Message `json:"content"`
	TokenId          int               `json:"token_id"`
	UseTimeSeconds   int               `json:"use_time_seconds"`
	IsStream         bool              `json:"is_stream"`
	Group            string            `json:"group"`
	Other            *LogOther         `json:"other"`
	CreatedAt        int64             `json:"created_at"`
}

// RecordConsumeLog 记录消费日志，返回插入的 log.Id（失败时返回 0）。
func RecordConsumeLog(c *gin.Context, userId int, params RecordConsumeLogParams) int {
	// Request plugin report hooks read what the request settled, whether or
	// not consume logs are kept.
	common.SetContextKey(c, constant.ContextKeyConsumeLog, &params)
	if !common.LogConsumeEnabled {
		return 0
	}
	logEntry := buildConsumeLog(c, userId, params)
	username := logEntry.Username
	createdAt := logEntry.CreatedAt
	err := createLog(logEntry)
	if err != nil {
		logger.LogError(c, "failed to record log: "+err.Error())
		return 0
	}
	if common.DataExportEnabled {
		var cacheReadTokens, cacheWriteTokens int
		if params.Other != nil {
			cacheReadTokens, _ = params.Other.public["cache_tokens"].(int)
			cacheWriteTokens, _ = params.Other.public["cache_write_tokens"].(int)
		}
		LogQuotaData(QuotaDataLogParams{
			CacheReadTokens: int64(cacheReadTokens), CacheCreationTokens: int64(cacheWriteTokens),
			UserID: userId, Username: username, ModelName: params.ModelName, Quota: params.Quota,
			CreatedAt: createdAt, TokenUsed: params.PromptTokens + params.CompletionTokens,
			UseGroup: params.Group, TokenID: params.TokenId, ChannelID: params.ChannelId, NodeName: common.NodeName,
		})
	}
	return logEntry.Id
}

func buildConsumeLog(c *gin.Context, userId int, params RecordConsumeLogParams) *Log {
	createdAt := params.CreatedAt
	if createdAt == 0 {
		createdAt = common.GetTimestamp()
	}
	ip := ""
	if c.Request != nil {
		ip = c.ClientIP()
	}
	content := params.Other.setContent(params.Content)
	return &Log{
		UserId:            userId,
		Username:          c.GetString("username"),
		CreatedAt:         createdAt,
		Type:              LogTypeConsume,
		Content:           content,
		PromptTokens:      params.PromptTokens,
		CompletionTokens:  params.CompletionTokens,
		TokenName:         params.TokenName,
		ModelName:         params.ModelName,
		Quota:             params.Quota,
		ChannelId:         params.ChannelId,
		TokenId:           params.TokenId,
		UseTime:           params.UseTimeSeconds,
		IsStream:          params.IsStream,
		Group:             params.Group,
		Ip:                ip,
		RequestId:         c.GetString(common.RequestIdKey),
		UpstreamRequestId: c.GetString(common.UpstreamRequestIdKey),
		Other:             params.Other.JSONString(),
	}
}

const (
	// ChannelNameSnapshotLookbackDays 限定渠道名兜底查询的时间窗。
	// `other LIKE` 不走索引，命中数又永远凑不满 limit，不加时间窗就会沿着
	// channel_id 索引把整个区间扫穿；这条查询占的是消费日志异步管线同一个
	// LOG_DB 连接池，不能让它长期占住连接（Rule 0 共享资源）。
	// 更早的已删渠道靠 platform_channel_daily_stats 的名称快照解析。
	ChannelNameSnapshotLookbackDays = 30
	// channelNameSnapshotQueryTimeout 是兜底闸门：解析不出名字只让「渠道」列
	// 留空，绝不值得拖住连接。
	channelNameSnapshotQueryTimeout = 3 * time.Second
	// channelNameSnapshotLikePattern 匹配 JSON 里的 channel_name 键本身，
	// 而不是任意含该子串的取值。
	channelNameSnapshotLikePattern = `%"channel_name":%`
)

func GetChannelNameSnapshotsFromLogs(ids []int) map[int]string {
	ctx, cancel := context.WithTimeout(context.Background(), channelNameSnapshotQueryTimeout)
	defer cancel()
	return GetChannelNameSnapshotsFromLogsWithContext(ctx, ids)
}

func GetChannelNameSnapshotsFromLogsWithContext(ctx context.Context, ids []int) map[int]string {
	result := make(map[int]string, len(ids))
	uniq := make([]int, 0, len(ids))
	seen := make(map[int]bool, len(ids))
	for _, id := range ids {
		if id == 0 || seen[id] {
			continue
		}
		seen[id] = true
		uniq = append(uniq, id)
	}
	if len(uniq) == 0 {
		return result
	}

	since := common.GetTimestamp() - int64(ChannelNameSnapshotLookbackDays)*24*60*60
	var logs []Log
	err := LOG_DB.WithContext(safeDBContext(ctx)).Model(&Log{}).
		Select("channel_id, other").
		Where("channel_id IN ? AND created_at >= ? AND other LIKE ?", uniq, since, channelNameSnapshotLikePattern).
		Order("created_at desc, id desc").
		Limit(len(uniq) * 20).
		Find(&logs).Error
	if err != nil {
		common.SysLog(fmt.Sprintf("failed to get channel name snapshots from logs: channel_ids=%v, error=%v", uniq, err))
		return result
	}
	for _, log := range logs {
		if result[log.ChannelId] != "" {
			continue
		}
		otherMap, _ := common.StrToMap(log.Other)
		if otherMap == nil {
			continue
		}
		// 中继链路把 channel_name 写在 admin_info 下（service.AppendRelayLogAdminInfo）；
		// 顶层是角色隔离之前的历史形状，仍然读一次以兼容窗口内的旧行。
		var name string
		if adminInfo, ok := otherMap[logOtherAdminInfoKey].(map[string]any); ok {
			name, _ = adminInfo["channel_name"].(string)
		}
		if strings.TrimSpace(name) == "" {
			name, _ = otherMap["channel_name"].(string)
		}
		if name = strings.TrimSpace(name); name != "" {
			result[log.ChannelId] = name
		}
	}
	return result
}

type RecordTaskBillingLogParams struct {
	UserId    int
	LogType   int
	Content   []*common.Message
	ChannelId int
	ModelName string
	Quota     int
	TokenId   int
	Group     string
	Other     *LogOther
	NodeName  string // 任务发起节点；为空时回退当前节点
}

func RecordTaskBillingLog(params RecordTaskBillingLogParams) int {
	if params.LogType == LogTypeConsume && !common.LogConsumeEnabled {
		return 0
	}
	username, _ := GetUsernameById(params.UserId, false)
	tokenName := ""
	if params.TokenId > 0 {
		if token, err := GetTokenById(params.TokenId); err == nil {
			tokenName = token.Name
		}
	}
	createdAt := common.GetTimestamp()
	other := params.Other
	log := &Log{
		UserId:    params.UserId,
		Username:  username,
		CreatedAt: createdAt,
		Type:      params.LogType,
		Content:   other.setContent(params.Content),
		TokenName: tokenName,
		ModelName: params.ModelName,
		Quota:     params.Quota,
		ChannelId: params.ChannelId,
		TokenId:   params.TokenId,
		Group:     params.Group,
		Other:     other.JSONString(),
	}
	err := createLog(log)
	if err != nil {
		common.SysLog("failed to record task billing log: " + err.Error())
		return 0
	}
	if params.LogType == LogTypeConsume && common.DataExportEnabled {
		nodeName := params.NodeName
		if nodeName == "" {
			nodeName = common.NodeName
		}
		LogQuotaData(QuotaDataLogParams{
			UserID:    params.UserId,
			Username:  username,
			ModelName: params.ModelName,
			Quota:     params.Quota,
			CreatedAt: createdAt,
			UseGroup:  params.Group,
			TokenID:   params.TokenId,
			ChannelID: params.ChannelId,
			NodeName:  nodeName,
		})
	}
	return log.Id
}

// LogFilter holds usage-log search criteria. Personal queries scope the logs
// by user ID before applying these filters.
type LogFilter struct {
	LogId             int
	UserID            int
	Type              int
	StartTimestamp    int64
	EndTimestamp      int64
	ModelName         string
	Username          string
	TokenName         string
	Channel           int
	Group             string
	RequestId         string
	UpstreamRequestId string
}

func (f LogFilter) apply(tx *gorm.DB) (*gorm.DB, error) {
	var err error
	if f.UserID > 0 {
		tx = tx.Where("logs.user_id = ?", f.UserID)
	}
	if f.Type != LogTypeUnknown {
		tx = tx.Where("logs.type = ?", f.Type)
	}
	if tx, err = applyExplicitLogTextFilter(tx, "logs.model_name", f.ModelName); err != nil {
		return nil, err
	}
	if tx, err = applyExplicitLogTextFilter(tx, "logs.username", f.Username); err != nil {
		return nil, err
	}
	if f.TokenName != "" {
		tx = tx.Where("logs.token_name = ?", f.TokenName)
	}
	if f.RequestId != "" {
		tx = tx.Where("logs.request_id = ?", f.RequestId)
	}
	if f.UpstreamRequestId != "" {
		tx = tx.Where("logs.upstream_request_id = ?", f.UpstreamRequestId)
	}
	if f.StartTimestamp != 0 {
		tx = tx.Where("logs.created_at >= ?", f.StartTimestamp)
	}
	if f.EndTimestamp != 0 {
		tx = tx.Where("logs.created_at <= ?", f.EndTimestamp)
	}
	if f.LogId > 0 {
		tx = tx.Where("logs.id = ?", f.LogId)
	}
	if f.Channel != 0 {
		tx = tx.Where("logs.channel_id = ?", f.Channel)
	}
	if f.Group != "" {
		tx = tx.Where("logs."+logGroupCol+" = ?", f.Group)
	}
	return tx, nil
}

func GetAllLogs(filter LogFilter, startIdx int, num int) (logs []*Log, total int64, err error) {
	return GetAllLogsWithContext(context.Background(), filter, startIdx, num)
}

func GetAllLogsWithContext(ctx context.Context, filter LogFilter, startIdx int, num int) (logs []*Log, total int64, err error) {
	ctx, cancel := logQueryContext(ctx)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	tx, err := filter.apply(LOG_DB.WithContext(ctx))
	if err != nil {
		return nil, 0, err
	}
	hasNonTypeFilter := filter.UserID > 0 || filter.ModelName != "" || filter.Username != "" || filter.TokenName != "" || filter.Channel != 0 || filter.LogId > 0 || filter.Group != "" || filter.RequestId != "" || filter.UpstreamRequestId != ""
	total, err = countLogsWithHourCache(ctx, filter.Type, filter.StartTimestamp, filter.EndTimestamp, hasNonTypeFilter, func() *gorm.DB { return tx.Model(&Log{}) })
	if err != nil {
		return nil, 0, err
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	order := "logs.created_at desc, logs.id desc"
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		order = clickHouseLogOrder("logs.")
	}
	err = tx.Order(order).Limit(num).Offset(startIdx).Find(&logs).Error
	if err != nil {
		return nil, 0, err
	}
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		assignDisplayLogIds(logs, startIdx)
	}

	channelIds := types.NewSet[int]()
	for _, log := range logs {
		if log.ChannelId != 0 {
			channelIds.Add(log.ChannelId)
		}
	}

	if channelIds.Len() > 0 {
		var channels []struct {
			Id   int    `gorm:"column:id"`
			Name string `gorm:"column:name"`
		}
		if common.MemoryCacheEnabled {
			// Cache get channel
			for _, channelId := range channelIds.Items() {
				if cacheChannel, err := CacheGetChannel(channelId); err == nil {
					channels = append(channels, struct {
						Id   int    `gorm:"column:id"`
						Name string `gorm:"column:name"`
					}{
						Id:   channelId,
						Name: cacheChannel.Name,
					})
				}
			}
		} else {
			// Bulk query channels from DB
			if err = DB.WithContext(ctx).Table("channels").Select("id, name").Where("id IN ?", channelIds.Items()).Find(&channels).Error; err != nil {
				return logs, total, err
			}
		}
		channelMap := make(map[int]string, len(channels))
		for _, channel := range channels {
			channelMap[channel.Id] = channel.Name
		}
		for i := range logs {
			logs[i].ChannelName = channelMap[logs[i].ChannelId]
		}
	}

	return logs, total, err
}

type EmployeeCustomerLogFilter struct {
	EmployeeUserId    int
	CustomerUserId    int
	LogType           int
	StartTimestamp    int64
	EndTimestamp      int64
	ModelName         string
	Username          string
	TokenName         string
	Channel           int
	LogId             int
	Group             string
	RequestId         string
	UpstreamRequestId string
	StartIdx          int
	PageSize          int
}

func getEmployeeCustomerLogUserIds(ctx context.Context, employeeUserId, customerUserId int) ([]int, error) {
	if employeeUserId <= 0 {
		return nil, nil
	}
	userIds := make([]int, 0, 8)
	if customerUserId <= 0 {
		userIds = append(userIds, employeeUserId)
	}
	customerUserIds := make([]int, 0)
	tx := DB.WithContext(ctx).Model(&User{}).
		Where("inviter_id = ? AND role = ?", employeeUserId, common.RoleCommonUser).
		Where("id NOT IN (?)", DB.Model(&EmployeeProfile{}).Select("user_id").Where("status = ?", CustomerStatusEnabled))
	if customerUserId > 0 {
		tx = tx.Where("id = ?", customerUserId)
	}
	if err := tx.Pluck("id", &customerUserIds).Error; err != nil {
		return nil, err
	}
	userIds = append(userIds, customerUserIds...)
	return userIds, nil
}

func applyEmployeeCustomerLogScope(tx *gorm.DB, employeeUserId, customerUserId int) *gorm.DB {
	if customerUserId <= 0 {
		return tx.Joins("LEFT JOIN users ON users.id = logs.user_id").
			Joins("LEFT JOIN employee_profiles ep ON ep.user_id = users.id AND ep.status = ?", CustomerStatusEnabled).
			Where("logs.user_id = ? OR (users.inviter_id = ? AND users.role = ? AND users.deleted_at IS NULL AND ep.user_id IS NULL)", employeeUserId, employeeUserId, common.RoleCommonUser)
	}
	tx = tx.Joins("JOIN users ON users.id = logs.user_id").
		Joins("LEFT JOIN employee_profiles ep ON ep.user_id = users.id AND ep.status = ?", CustomerStatusEnabled).
		Where("users.inviter_id = ? AND users.role = ? AND users.deleted_at IS NULL AND ep.user_id IS NULL", employeeUserId, common.RoleCommonUser)
	return tx.Where("logs.user_id = ?", customerUserId)
}

func applyEmployeeCustomerLogUserScope(tx *gorm.DB, filter EmployeeCustomerLogFilter) (*gorm.DB, bool, error) {
	if LOG_DB == DB {
		return applyEmployeeCustomerLogScope(tx, filter.EmployeeUserId, filter.CustomerUserId), false, nil
	}
	userIds, err := getEmployeeCustomerLogUserIds(tx.Statement.Context, filter.EmployeeUserId, filter.CustomerUserId)
	if err != nil {
		return nil, false, err
	}
	if len(userIds) == 0 {
		return tx, true, nil
	}
	return tx.Where("logs.user_id IN ?", userIds), false, nil
}

func applyEmployeeCustomerLogFilters(tx *gorm.DB, filter EmployeeCustomerLogFilter) (*gorm.DB, error) {
	var err error
	if filter.LogType != LogTypeUnknown {
		tx = tx.Where("logs.type = ?", filter.LogType)
	}
	if tx, err = applyExplicitLogTextFilter(tx, "logs.model_name", filter.ModelName); err != nil {
		return nil, err
	}
	if tx, err = applyExplicitLogTextFilter(tx, "logs.username", filter.Username); err != nil {
		return nil, err
	}
	if filter.TokenName != "" {
		tx = tx.Where("logs.token_name = ?", filter.TokenName)
	}
	if filter.RequestId != "" {
		tx = tx.Where("logs.request_id = ?", filter.RequestId)
	}
	if filter.UpstreamRequestId != "" {
		tx = tx.Where("logs.upstream_request_id = ?", filter.UpstreamRequestId)
	}
	if filter.StartTimestamp != 0 {
		tx = tx.Where("logs.created_at >= ?", filter.StartTimestamp)
	}
	if filter.EndTimestamp != 0 {
		tx = tx.Where("logs.created_at <= ?", filter.EndTimestamp)
	}
	if filter.Channel != 0 {
		tx = tx.Where("logs.channel_id = ?", filter.Channel)
	}
	if filter.LogId > 0 {
		tx = tx.Where("logs.id = ?", filter.LogId)
	}
	if filter.Group != "" {
		tx = tx.Where("logs."+logGroupCol+" = ?", filter.Group)
	}
	return tx, nil
}

// employeeHiddenLogOtherKeys are the top-level other keys the employee view of
// customer logs removes: the channel name (error logs written before it left
// other still carry it) and the root-only and audit scopes. admin_info stays:
// the employee log page shows the admin fields (retry chain, channel affinity,
// multi-key index). A matched rule adds the user-facing replacement content, not
// these diagnostic fields.
var employeeHiddenLogOtherKeys = []string{"channel_name", logOtherRootInfoKey, logOtherAuditInfoKey}

// employeeHiddenAdminInfoKeys are admin_info keys the employee view removes
// although it keeps admin_info: timeout_absorbed is the platform's cost of a
// timed-out request, an internal figure (relay-timeout-cost-bearing.md §4);
// channel_name is where relay logs record the channel name (AppendRelayLogAdminInfo).
var employeeHiddenAdminInfoKeys = []string{"timeout_absorbed", "channel_name"}

// employeeHiddenLogOtherMarkers is the cheap substring pre-check for both lists.
var employeeHiddenLogOtherMarkers = append(append([]string{}, employeeHiddenLogOtherKeys...), employeeHiddenAdminInfoKeys...)

// formatEmployeeLogs 生成员工查看客户日志的视图：抹掉渠道名称（员工只看渠道编号定位问题，
// 供应渠道的名称属于内部信息）、仅 root / 审计可见的 root_info、audit_info，以及 admin_info 里的
// 平台成本字段（timeout_absorbed）与渠道名称（channel_name）。
// 其余 other 值保持原始 JSON；无须去掉任何键时 other 原样返回，无法解析且含这些键时返回 {}。
func formatEmployeeLogs(logs []*Log) {
	attachMatchedErrorReplacements(logs)
	for i := range logs {
		logs[i].ChannelName = ""
		hidden := false
		for _, key := range employeeHiddenLogOtherMarkers {
			if strings.Contains(logs[i].Other, `"`+key+`"`) {
				hidden = true
				break
			}
		}
		if !hidden {
			logs[i].redactPublicErrors()
			continue
		}
		fields := parseLogOtherFields(logs[i].Other)
		if fields == nil {
			logs[i].Other = "{}"
			logs[i].redactPublicErrors()
			continue
		}
		changed := false
		for _, key := range employeeHiddenLogOtherKeys {
			if _, ok := fields[key]; ok {
				delete(fields, key)
				changed = true
			}
		}
		if adminInfo := fields.object(logOtherAdminInfoKey); adminInfo != nil {
			adminChanged := false
			for _, key := range employeeHiddenAdminInfoKeys {
				if _, ok := adminInfo[key]; ok {
					delete(adminInfo, key)
					adminChanged = true
				}
			}
			if adminChanged {
				if !fields.set(logOtherAdminInfoKey, adminInfo) {
					delete(fields, logOtherAdminInfoKey)
				}
				changed = true
			}
		}
		if changed {
			logs[i].Other = fields.encode()
		}
		logs[i].redactPublicErrors()
	}
}

func GetEmployeeCustomerLogs(filter EmployeeCustomerLogFilter) (logs []*Log, total int64, err error) {
	return GetEmployeeCustomerLogsWithContext(context.Background(), filter)
}

func GetEmployeeCustomerLogsWithContext(ctx context.Context, filter EmployeeCustomerLogFilter) (logs []*Log, total int64, err error) {
	ctx, cancel := logQueryContext(ctx)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	tx, empty, err := applyEmployeeCustomerLogUserScope(LOG_DB.WithContext(ctx).Model(&Log{}), filter)
	if err != nil {
		return nil, 0, err
	}
	if empty {
		return []*Log{}, 0, nil
	}
	if tx, err = applyEmployeeCustomerLogFilters(tx, filter); err != nil {
		return nil, 0, err
	}
	if err = tx.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	if err = tx.Order("logs.created_at desc, logs.id desc").Limit(filter.PageSize).Offset(filter.StartIdx).Find(&logs).Error; err != nil {
		return nil, 0, err
	}
	formatEmployeeLogs(logs)
	return logs, total, nil
}

const logSearchCountLimit = 10000

func GetUserLogs(userId int, filter LogFilter, startIdx int, num int) (logs []*Log, total int64, err error) {
	return GetUserLogsWithContext(context.Background(), userId, filter, startIdx, num)
}

func GetUserLogsWithContext(ctx context.Context, userId int, filter LogFilter, startIdx int, num int) (logs []*Log, total int64, err error) {
	ctx, cancel := logQueryContext(ctx)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	tx, err := filter.apply(LOG_DB.WithContext(ctx).Where("logs.user_id = ?", userId))
	if err != nil {
		return nil, 0, err
	}
	countQuery := tx.Session(&gorm.Session{}).Model(&Log{}).Select("1").Limit(logSearchCountLimit)
	err = LOG_DB.WithContext(ctx).Table("(?) AS bounded_logs", countQuery).Count(&total).Error
	if err != nil {
		common.SysError(common.LogText("failed to count user logs: %s", err.Error()))
		return nil, 0, common.NewMessage("Failed to query logs")
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	order := "logs.id desc"
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		order = clickHouseLogOrder("logs.")
	}
	err = tx.Order(order).Limit(num).Offset(startIdx).Find(&logs).Error
	if err != nil {
		common.SysError(common.LogText("failed to search user logs: %s", err.Error()))
		return nil, 0, common.NewMessage("Failed to query logs")
	}

	formatUserLogs(logs, startIdx)
	return logs, total, err
}

// StreamAllLogs calls fn with each log matching filter, newest first, as an
// administrator with role sees it. Rows are read one at a time, so an export
// never holds the whole result in memory.
func StreamAllLogs(ctx context.Context, filter LogFilter, role int, fn func(*Log) error) error {
	tx, err := filter.apply(LOG_DB.WithContext(ctx))
	if err != nil {
		return err
	}
	visibility := logOtherVisibilityAdmin
	if role >= common.RoleRootUser {
		visibility = logOtherVisibilityRoot
	}
	channelNames := make(map[int]string)
	return streamLogs(tx, "logs.created_at desc, logs.id desc", func(log *Log) error {
		if log.ChannelId != 0 {
			name, ok := channelNames[log.ChannelId]
			if !ok {
				if channel, err := CacheGetChannel(log.ChannelId); err == nil {
					name = channel.Name
				}
				channelNames[log.ChannelId] = name
			}
			log.ChannelName = name
		}
		log.formatForViewer(visibility)
		return fn(log)
	})
}

// StreamUserLogs is StreamAllLogs for one user's own logs, shaped like the
// user log list.
func StreamUserLogs(ctx context.Context, userId int, filter LogFilter, fn func(*Log) error) error {
	tx, err := filter.apply(LOG_DB.WithContext(ctx).Where("logs.user_id = ?", userId))
	if err != nil {
		return err
	}
	count := 0
	return streamLogs(tx, "logs.id desc", func(log *Log) error {
		count++
		log.Id = count
		log.ChannelName = ""
		log.formatForViewer(logOtherVisibilityUser)
		return fn(log)
	})
}

func streamLogs(tx *gorm.DB, order string, fn func(*Log) error) error {
	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		order = clickHouseLogOrder("logs.")
	}
	rows, err := tx.Model(&Log{}).Order(order).Rows()
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var log Log
		if err := LOG_DB.ScanRows(rows, &log); err != nil {
			return err
		}
		if err := fn(&log); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return reportDirectDatabaseError(tx, err)
	}
	return nil
}

type Stat struct {
	Quota int `json:"quota"`
	Rpm   int `json:"rpm"`
	Tpm   int `json:"tpm"`
}

// ChannelGroupConsumption 按「渠道 + 分组」聚合的消费额度，用于平台级成本/利润估算。
type ChannelGroupConsumption struct {
	ChannelId int    `json:"channel_id" gorm:"column:channel_id"`
	GroupName string `json:"group_name" gorm:"column:group_name"`
	Quota     int64  `json:"quota" gorm:"column:quota"`
}

// GetConsumptionByChannelGroup 返回时间范围内、按渠道与分组聚合的消费额度（仅消费类日志）。
// 跨库安全：仅使用标准 SUM/GROUP BY，分组列通过 logGroupCol 处理保留字引号差异。
func GetConsumptionByChannelGroup(startTimestamp, endTimestamp int64) ([]ChannelGroupConsumption, error) {
	var rows []ChannelGroupConsumption
	tx := LOG_DB.Table("logs").
		Select("channel_id as channel_id, "+logGroupCol+" as group_name, COALESCE(SUM(quota),0) as quota").
		Where("type = ?", LogTypeConsume)
	if startTimestamp != 0 {
		tx = tx.Where("created_at >= ?", startTimestamp)
	}
	if endTimestamp != 0 {
		tx = tx.Where("created_at <= ?", endTimestamp)
	}
	tx = tx.Group("channel_id, " + logGroupCol)
	err := tx.Scan(&rows).Error
	return rows, err
}

func SumUsedQuota(logType int, startTimestamp int64, endTimestamp int64, modelName string, username string, tokenName string, channel int, group string) (stat Stat, err error) {
	return SumUsedQuotaWithContext(context.Background(), logType, startTimestamp, endTimestamp, modelName, username, tokenName, channel, group)
}

func SumUserUsedQuota(userId int, startTimestamp int64, endTimestamp int64, modelName, tokenName string, channel int, group string) (Stat, error) {
	if userId <= 0 {
		return Stat{}, common.NewMessage("Invalid user ID")
	}
	return SumUsedQuotaWithFilter(context.Background(), LogFilter{
		UserID: userId, Type: LogTypeConsume, StartTimestamp: startTimestamp, EndTimestamp: endTimestamp,
		ModelName: modelName, TokenName: tokenName, Channel: channel, Group: group,
	})
}

func SumUsedQuotaWithContext(ctx context.Context, logType int, startTimestamp int64, endTimestamp int64, modelName string, username string, tokenName string, channel int, group string) (stat Stat, err error) {
	return SumUsedQuotaWithFilter(ctx, LogFilter{
		Type: logType, StartTimestamp: startTimestamp, EndTimestamp: endTimestamp,
		ModelName: modelName, Username: username, TokenName: tokenName, Channel: channel, Group: group,
	})
}

// SumUsedQuotaWithFilter preserves the list's exact search filters while keeping
// consumption-only quota and the live, last-60-seconds RPM/TPM semantics.
func SumUsedQuotaWithFilter(ctx context.Context, filter LogFilter) (stat Stat, err error) {
	ctx, cancel := logQueryContext(ctx)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return stat, err
	}
	filter.Type = LogTypeConsume
	tx, err := filter.apply(LOG_DB.WithContext(ctx).Table("logs").Select("COALESCE(sum(quota), 0) quota"))
	if err != nil {
		return stat, err
	}

	// RPM/TPM use the same identity filters, but keep their live time window.
	rateFilter := filter
	rateFilter.StartTimestamp = time.Now().Add(-60 * time.Second).Unix()
	rateFilter.EndTimestamp = 0
	rpmTpmQuery, err := rateFilter.apply(LOG_DB.WithContext(ctx).Table("logs").
		Select("count(*) rpm, COALESCE(sum(prompt_tokens), 0) + COALESCE(sum(completion_tokens), 0) tpm"))
	if err != nil {
		return stat, err
	}

	// 额度是整个区间的聚合，无筛选时走小时缓存分解：命中后只需扫两端各 ≤1 小时。
	// rpm/tpm 只看最近 60 秒，本来就便宜，维持实时查询。
	// 注意这里不看传入的 Type：本函数历来恒按 LogTypeConsume 统计，
	// 而缓存里的 Quota 也只累加消费类日志，两者口径一致。
	hasNonTypeFilter := filter.UserID > 0 || filter.Username != "" || filter.TokenName != "" || filter.ModelName != "" ||
		filter.Channel != 0 || filter.Group != "" || filter.LogId > 0 || filter.RequestId != "" || filter.UpstreamRequestId != ""
	cachedQuota, quotaFromCache := sumConsumeQuotaWithHourCache(ctx, filter.StartTimestamp, filter.EndTimestamp, hasNonTypeFilter)

	// 执行查询。GORM v1.25.12 起 Scan 会清零目标结构体中未匹配的字段，
	// 因此 rpm/tpm 必须扫进独立结构体再合并，否则会把已取到的 quota 覆盖为 0。
	// 回落到整段 SUM 时同样挂超时：那条查询要扫全区间，是最可能长时间占住
	// LOG_DB 连接的一条，而连接占用正是本次改造要解决的问题。
	if err := ctx.Err(); err != nil {
		return stat, err
	}
	if quotaFromCache {
		stat.Quota = int(cachedQuota)
	} else if err := tx.Scan(&stat).Error; err != nil {
		common.SysError("failed to query log stat: " + err.Error())
		return stat, errors.New("查询统计数据失败")
	}
	if err := ctx.Err(); err != nil {
		return stat, err
	}
	var rateStat Stat
	if err := rpmTpmQuery.Scan(&rateStat).Error; err != nil {
		common.SysError("failed to query rpm/tpm stat: " + err.Error())
		return stat, errors.New("查询统计数据失败")
	}
	stat.Rpm = rateStat.Rpm
	stat.Tpm = rateStat.Tpm

	return stat, nil
}

func SumEmployeeCustomerUsedQuota(filter EmployeeCustomerLogFilter) (stat Stat, err error) {
	return SumEmployeeCustomerUsedQuotaWithContext(context.Background(), filter)
}

func SumEmployeeCustomerUsedQuotaWithContext(ctx context.Context, filter EmployeeCustomerLogFilter) (stat Stat, err error) {
	ctx, cancel := logQueryContext(ctx)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return stat, err
	}
	tx, empty, err := applyEmployeeCustomerLogUserScope(LOG_DB.WithContext(ctx).Table("logs").Select("sum(logs.quota) quota"), filter)
	if err != nil {
		return stat, err
	}
	if empty {
		return stat, nil
	}
	rpmTpmQuery, empty, err := applyEmployeeCustomerLogUserScope(LOG_DB.WithContext(ctx).Table("logs").Select("count(*) rpm, sum(logs.prompt_tokens) + sum(logs.completion_tokens) tpm"), filter)
	if err != nil {
		return stat, err
	}
	if empty {
		return stat, nil
	}

	filter.LogType = LogTypeUnknown
	if tx, err = applyEmployeeCustomerLogFilters(tx, filter); err != nil {
		return stat, err
	}
	if rpmTpmQuery, err = applyEmployeeCustomerLogFilters(rpmTpmQuery, filter); err != nil {
		return stat, err
	}

	tx = tx.Where("logs.type = ?", LogTypeConsume)
	rpmTpmQuery = rpmTpmQuery.Where("logs.type = ?", LogTypeConsume)
	rpmTpmQuery = rpmTpmQuery.Where("logs.created_at >= ?", time.Now().Add(-60*time.Second).Unix())

	if err := tx.Scan(&stat).Error; err != nil {
		common.SysError("failed to query employee customer log stat: " + err.Error())
		return stat, errors.New("查询统计数据失败")
	}
	// GORM v1.25.12 起 Scan 会清零未匹配字段，rpm/tpm 需扫进独立结构体再合并。
	var rpmTpm Stat
	if err := rpmTpmQuery.Scan(&rpmTpm).Error; err != nil {
		common.SysError("failed to query employee customer rpm/tpm stat: " + err.Error())
		return stat, errors.New("查询统计数据失败")
	}
	stat.Rpm = rpmTpm.Rpm
	stat.Tpm = rpmTpm.Tpm
	return stat, nil
}

func SumUsedToken(logType int, startTimestamp int64, endTimestamp int64, modelName string, username string, tokenName string) (token int) {
	tx := LOG_DB.Table("logs").Select("COALESCE(sum(prompt_tokens), 0) + COALESCE(sum(completion_tokens), 0)")
	if username != "" {
		tx = tx.Where("username = ?", username)
	}
	if tokenName != "" {
		tx = tx.Where("token_name = ?", tokenName)
	}
	if startTimestamp != 0 {
		tx = tx.Where("created_at >= ?", startTimestamp)
	}
	if endTimestamp != 0 {
		tx = tx.Where("created_at <= ?", endTimestamp)
	}
	if modelName != "" {
		tx = tx.Where("model_name = ?", modelName)
	}
	tx.Where("type = ?", LogTypeConsume).Scan(&token)
	return token
}

// oldLogCleanupQuery deletes every old logs row except type=LogTypeTopup.
// A NULL type is treated as unknown and remains deletable.
func oldLogCleanupQuery(dialect string, targetTimestamp int64) (string, []any) {
	column := "`type`"
	if dialect == "postgres" {
		column = `"type"`
	}
	return "created_at < ? AND COALESCE(" + column + ", 0) <> ?", []any{targetTimestamp, LogTypeTopup}
}

func CountOldLog(ctx context.Context, targetTimestamp int64) (int64, error) {
	clause, args := oldLogCleanupQuery(LOG_DB.Dialector.Name(), targetTimestamp)
	var total int64
	if err := LOG_DB.WithContext(ctx).Model(&Log{}).Where(clause, args...).Count(&total).Error; err != nil {
		return 0, err
	}
	return total, nil
}

func DeleteOldLogBatch(ctx context.Context, targetTimestamp int64, limit int) (int64, error) {
	if limit <= 0 {
		limit = 100
	}
	if nil != ctx.Err() {
		return 0, ctx.Err()
	}

	if common.UsingLogDatabase(common.DatabaseTypeClickHouse) {
		// ClickHouse DELETE is a heavy mutation that rewrites data parts, so
		// per-batch mutations would be pathologically slow. Remove all matching
		// rows in a single synchronous mutation regardless of limit; the reported
		// count lets the caller's progress loop complete in one pass.
		total, err := CountOldLog(ctx, targetTimestamp)
		if err != nil {
			return 0, err
		}
		if total == 0 {
			return 0, nil
		}
		clause, args := oldLogCleanupQuery(LOG_DB.Dialector.Name(), targetTimestamp)
		if err := LOG_DB.WithContext(ctx).Exec(
			"ALTER TABLE logs DELETE WHERE "+clause+" SETTINGS mutations_sync = 1",
			args...,
		).Error; err != nil {
			return 0, err
		}
		return total, nil
	}

	// 先取一批主键再按主键删：`DELETE ... LIMIT` 只有 MySQL 支持，PostgreSQL
	// 与默认编译的 SQLite 都会静默丢掉这个 LIMIT，一条语句就把整段区间删空，
	// 并长时间持有事务与连接——而这条连接池正是消费日志异步管线在用的
	// （Rule 0 / Rule 2）。取主键的排序跟索引 idx_created_at_id 一致。
	clause, args := oldLogCleanupQuery(LOG_DB.Dialector.Name(), targetTimestamp)
	var ids []int
	if err := LOG_DB.WithContext(ctx).Model(&Log{}).
		Where(clause, args...).
		Order("created_at, id").
		Limit(limit).
		Pluck("id", &ids).Error; err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	result := LOG_DB.WithContext(ctx).Where("id IN ?", ids).Delete(&Log{})
	if nil != result.Error {
		return 0, result.Error
	}
	return result.RowsAffected, nil
}

// userLogLanguage is the user's language for the fallback text; a seam for tests.
var userLogLanguage = GetUserLanguage

// MaskErrorLogContentForUser returns an error log's content as its owner may
// see it, for views outside formatUserLogs (the self-service export). lang is
// the viewer's language, for the built-in fallback text.
func MaskErrorLogContentForUser(log *Log, lang string) string {
	if log == nil || log.Type != LogTypeError || !operation_setting.RelayErrorDisplayEnabled() {
		if log == nil {
			return ""
		}
		return log.Content
	}
	masked := *log
	maskErrorLogForUser(&masked, parseLogOtherFields(log.Other), storedStreamTerminalInput(log), storedRelayErrorGroup(log), func(int) string { return lang })
	return masked.Content
}

// explicitRelayErrorReplacement reports a replace or edit the rule itself
// asked for. Truncated is the length cap on a keep or a miss: that decision
// still has Replace set, and a keep keeps its rule index.
func explicitRelayErrorReplacement(decision operation_setting.RelayErrorDecision) bool {
	return decision.Replace && decision.RuleIndex >= 0 && !decision.Truncated
}

// attachMatchedErrorReplacements fills ReplacedContent with the user-facing
// content when a replace or edit rule matches. Content keeps the stored
// original for privileged views. A keep, including the over-long safety cap, a
// miss, and the upstream fallback leave ReplacedContent empty. Diagnostic
// metadata stays unchanged.
func attachMatchedErrorReplacements(logs []*Log) {
	if !operation_setting.RelayErrorDisplayEnabled() {
		return
	}
	languages := make(map[int]string)
	for _, log := range logs {
		if log == nil {
			continue
		}
		log.ReplacedContent = ""
		if log.Type != LogTypeError {
			continue
		}
		in, _ := relayErrorLogInput(log, parseLogOtherFields(log.Other), storedStreamTerminalInput(log), storedRelayErrorGroup(log), "")
		decision := operation_setting.DecideRelayError(in)
		if !explicitRelayErrorReplacement(decision) {
			continue
		}
		lang, loaded := languages[log.UserId]
		if !loaded {
			lang = userLogLanguage(log.UserId)
			languages[log.UserId] = lang
		}
		in.Lang = lang
		decision = operation_setting.DecideRelayError(in)
		if !explicitRelayErrorReplacement(decision) {
			continue
		}
		replacement := decision.Message
		if log.RequestId != "" {
			replacement = common.MessageWithRequestId(decision.Message, log.RequestId)
		}
		log.ReplacedContent = common.PublicErrorText(replacement)
	}
}

// storedRelayErrorGroup reads private metadata before user projection. A
// present snapshot, including unknown or invalid values, never falls back to
// the public group. Only older rows without a snapshot use that column.
func storedRelayErrorGroup(log *Log) string {
	if log == nil {
		return ""
	}
	if log.Type == LogTypeError {
		fields := parseLogOtherFields(log.Other)
		if fields == nil && strings.TrimSpace(log.Other) != "" {
			return ""
		}
		admin := fields.object(logOtherAdminInfoKey)
		if _, exists := fields[logOtherAdminInfoKey]; exists && admin == nil {
			return ""
		}
		if raw, exists := admin[operation_setting.RelayErrorGroupKey]; exists {
			group, _ := rawJSONString(raw)
			return operation_setting.ResolveRelayErrorGroup(group, "")
		}
	}
	return operation_setting.ResolveRelayErrorGroup(log.Group, "")
}

// storedStreamTerminalInput returns the error code and text the terminal frame
// of a failed stream was decided with, which its settlement error log keeps in
// admin_info (service.FinalizeConsumptionSettlement); nil for any other log and
// for rows written before it was recorded. log.Other must not be projected yet:
// the user projection removes admin_info.
func storedStreamTerminalInput(log *Log) *operation_setting.RelayErrorInput {
	if log == nil || log.Type != LogTypeError || !strings.Contains(log.Other, `"`+operation_setting.RelayStreamMatchCodeKey+`"`) {
		return nil
	}
	adminInfo := parseLogOtherFields(log.Other).object(logOtherAdminInfoKey)
	if adminInfo == nil {
		return nil
	}
	code, codeOK := rawJSONString(adminInfo[operation_setting.RelayStreamMatchCodeKey])
	message, messageOK := rawJSONString(adminInfo[operation_setting.RelayStreamMatchMessageKey])
	if !codeOK || !messageOK {
		return nil
	}
	truncated := string(adminInfo[operation_setting.RelayStreamMatchTruncatedKey]) == "true"
	return &operation_setting.RelayErrorInput{ErrorCode: code, Message: message, Truncated: truncated}
}

// isStreamFailureErrorLog reports whether an error log is the settlement of a
// stream that failed after its headers went out with nothing to charge
// (service.FinalizeConsumptionSettlement). Such a row has no error type; the
// settlement records error_code upstream_stream_error, or relay_timeout when our
// own time limit cut the stream. Rows written before it recorded a code are
// recognised by a stream_result that failed for a reason other than the client
// leaving.
func isStreamFailureErrorLog(fields logOtherFields, errorType, errorCode string) bool {
	if errorType != "" {
		return false
	}
	switch errorCode {
	case operation_setting.RelayStreamErrorCode, operation_setting.RelayTimeoutErrorCode:
		return true
	case "":
	default:
		return false
	}
	var result struct {
		Failed     bool `json:"failed"`
		ClientGone bool `json:"client_gone"`
	}
	raw, ok := fields["stream_result"]
	if !ok || common.GetJsonType(raw) != "object" || common.Unmarshal(raw, &result) != nil {
		return false
	}
	return result.Failed && !result.ClientGone
}

func relayErrorLogInput(log *Log, fields logOtherFields, streamInput *operation_setting.RelayErrorInput, group, lang string) (operation_setting.RelayErrorInput, bool) {
	errorType, errorCode := fields.str("error_type"), fields.str("error_code")
	in := operation_setting.RelayErrorInput{
		Upstream:   operation_setting.IsUpstreamRelayErrorKind(errorType, errorCode),
		StatusCode: fields.integer("status_code"),
		ErrorCode:  errorCode,
		Message:    log.Content,
	}
	streamFailure := isStreamFailureErrorLog(fields, errorType, errorCode)
	if streamFailure {
		// Decided as the stream's terminal frame was: the upstream's error, or our
		// own time limit (error_code relay_timeout). The status was already sent,
		// so a rule's status override did not reach the client and is not shown.
		in = operation_setting.StreamFailureRelayErrorInput(errorCode == operation_setting.RelayTimeoutErrorCode, log.Content)
		if streamInput != nil {
			// The frame's own error code and text, so rules keyed on them decide
			// the log exactly as they decided the frame. Older rows match with
			// the stream-failure code and the whole content.
			in.ErrorCode, in.Message, in.Truncated = streamInput.ErrorCode, streamInput.Message, streamInput.Truncated
		}
	}
	in.Lang = lang
	in.Group = group
	return in, streamFailure
}

// maskErrorLogForUser applies the relay error display configuration to an error
// log a user is about to see. The stored row keeps the original; it is rewritten
// at read time so rule changes also cover past logs. streamInput
// is the stream-failure row's recorded terminal-frame input
// (storedStreamTerminalInput), or nil. Reports whether fields was changed.
func maskErrorLogForUser(log *Log, fields logOtherFields, streamInput *operation_setting.RelayErrorInput, group string, langOf func(userId int) string) bool {
	in, streamFailure := relayErrorLogInput(log, fields, streamInput, group, langOf(log.UserId))
	content, statusCode, replaced := operation_setting.MaskRelayErrorLogInputForUser(in, log.RequestId)
	if !replaced {
		return false
	}
	log.Content = content
	if fields == nil {
		return false
	}
	changed := false
	// The client got the rule's status; the upstream's own one is part of what
	// the override hides.
	if _, ok := fields["status_code"]; ok && statusCode > 0 && !streamFailure {
		changed = fields.set("status_code", statusCode) || changed
	}
	if in.Upstream && !streamFailure {
		// The upstream's own code would still tell the user what the upstream is.
		// A stream failure's code is ours.
		changed = fields.set("error_type", "new_api_error") || changed
		changed = fields.set("error_code", "upstream_error") || changed
	}
	return changed
}

// maskStreamStatusForUser applies the same configuration to the error texts a
// consume log keeps in stream_status: a stream that failed after output is
// settled, not logged as an error, and the legacy stream path records the
// upstream's text there. The status and end_reason classification is ours and
// stays. Only string texts are rewritten; other values keep their raw JSON.
// Reports whether any text was rewritten.
func maskStreamStatusForUser(fields logOtherFields, userId int, group string, langOf func(userId int) string) bool {
	status := fields.object("stream_status")
	if status == nil {
		return false
	}
	mask := func(raw json.RawMessage) (json.RawMessage, bool) {
		text, ok := rawJSONString(raw)
		if !ok {
			return raw, false
		}
		masked, replaced := operation_setting.MaskRelayStreamErrorForUser(text, langOf(userId), group)
		if !replaced {
			return raw, false
		}
		encoded, err := common.Marshal(masked)
		if err != nil {
			return raw, false
		}
		return encoded, true
	}
	changed := false
	if raw, ok := status["end_error"]; ok {
		if masked, replaced := mask(raw); replaced {
			status["end_error"], changed = masked, true
		}
	}
	var messages []json.RawMessage
	if raw, ok := status["errors"]; ok && common.GetJsonType(raw) == "array" && common.Unmarshal(raw, &messages) == nil {
		messagesChanged := false
		for i, raw := range messages {
			if masked, replaced := mask(raw); replaced {
				messages[i], messagesChanged = masked, true
			}
		}
		if messagesChanged && status.set("errors", messages) {
			changed = true
		}
	}
	return changed && fields.set("stream_status", status)
}
