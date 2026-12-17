package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	relaychannel "github.com/QuantumNous/new-api/relay/channel"
	"github.com/QuantumNous/new-api/relay/channel/ollama"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/request_plugin_setting"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const maskedChannelSensitiveToken = "***"

type OpenAIModel struct {
	ID         string         `json:"id"`
	Object     string         `json:"object"`
	Created    int64          `json:"created"`
	OwnedBy    string         `json:"owned_by"`
	Metadata   map[string]any `json:"metadata,omitempty"`
	Permission []struct {
		ID                 string `json:"id"`
		Object             string `json:"object"`
		Created            int64  `json:"created"`
		AllowCreateEngine  bool   `json:"allow_create_engine"`
		AllowSampling      bool   `json:"allow_sampling"`
		AllowLogprobs      bool   `json:"allow_logprobs"`
		AllowSearchIndices bool   `json:"allow_search_indices"`
		AllowView          bool   `json:"allow_view"`
		AllowFineTuning    bool   `json:"allow_fine_tuning"`
		Organization       string `json:"organization"`
		Group              string `json:"group"`
		IsBlocking         bool   `json:"is_blocking"`
	} `json:"permission"`
	Root   string `json:"root"`
	Parent string `json:"parent"`
}

type OpenAIModelsResponse struct {
	Data    []OpenAIModel `json:"data"`
	Success bool          `json:"success"`
}

func parseStatusFilter(statusParam string) int {
	switch strings.ToLower(statusParam) {
	case "enabled", "1":
		return common.ChannelStatusEnabled
	case "disabled", "0":
		return 0
	default:
		return -1
	}
}

func clearChannelInfo(channel *model.Channel) {
	channel.OtherInfo = common.PublicErrorFieldsJSON(channel.OtherInfo)
	channel.BalanceDetail = channel.GetBalanceDetail()
	if channel.ChannelInfo.IsMultiKey {
		channel.ChannelInfo.MultiKeyDisabledReason = nil
		channel.ChannelInfo.MultiKeyDisabledTime = nil
	}
}

func sanitizeChannelSensitiveSettingsForDisplay(channel *model.Channel) {
	if channel == nil {
		return
	}
	setting := channel.GetSetting()
	if setting.AccountBalanceToken == "" {
		return
	}
	setting.AccountBalanceToken = maskedChannelSensitiveToken
	channel.SetSetting(setting)
}

func preserveSensitiveChannelSettingsForUpdate(channel *model.Channel, originChannel *model.Channel) {
	if channel == nil || originChannel == nil || channel.Setting == nil || *channel.Setting == "" {
		return
	}
	originSetting := originChannel.GetSetting()
	if originSetting.AccountBalanceToken == "" {
		return
	}
	settings := map[string]json.RawMessage{}
	if err := common.UnmarshalJsonStr(*channel.Setting, &settings); err != nil || settings == nil {
		return
	}
	rawToken, provided := settings["account_balance_token"]
	if !provided {
		return
	}
	var incomingToken string
	if err := common.Unmarshal(rawToken, &incomingToken); err != nil {
		return
	}
	// 仅当提交的是脱敏占位符（编辑表单加载的 ***，用户未改动）时才保留原 Token。
	// 空串表示用户主动清空，必须真正清除——否则旧 Token 会被悄悄恢复，无法关闭该凭证配置。
	if strings.TrimSpace(incomingToken) != maskedChannelSensitiveToken {
		return
	}
	encodedToken, err := common.Marshal(originSetting.AccountBalanceToken)
	if err != nil {
		return
	}
	settings["account_balance_token"] = encodedToken
	encoded, err := common.Marshal(settings)
	if err != nil {
		return
	}
	channel.Setting = common.GetPointer(string(encoded))
}

func channelIDsFromChannels(channels []*model.Channel) []int {
	ids := make([]int, 0, len(channels))
	for _, channel := range channels {
		if channel != nil && channel.Id > 0 {
			ids = append(ids, channel.Id)
		}
	}
	return ids
}

func closeActiveChannelWebSockets(channelIDs []int) {
	service.CloseActiveWebSocketsForChannels(channelIDs, service.ChannelDisabledCloseReason)
}

func hasEnabledMultiKey(channel *model.Channel) bool {
	if channel == nil || !channel.ChannelInfo.IsMultiKey {
		return true
	}
	keys := channel.GetKeys()
	if len(keys) == 0 {
		return false
	}
	for i := range keys {
		if channel.ChannelInfo.MultiKeyStatusList == nil {
			return true
		}
		if status, ok := channel.ChannelInfo.MultiKeyStatusList[i]; !ok || status == common.ChannelStatusEnabled {
			return true
		}
	}
	return false
}

func disableMultiKeyChannelIfUnavailable(channel *model.Channel) bool {
	if channel == nil || !channel.ChannelInfo.IsMultiKey || hasEnabledMultiKey(channel) {
		return false
	}
	if channel.Status != common.ChannelStatusEnabled {
		return true
	}
	channel.Status = common.ChannelStatusManuallyDisabled
	info := channel.GetOtherInfo()
	info["status_reason"] = model.ChannelStatusReasonAllKeysDisabled
	info["status_time"] = common.GetTimestamp()
	channel.SetOtherInfo(info)
	return true
}

func restoreMultiKeyChannelIfAvailable(channel *model.Channel) {
	// Manual key disables and request-driven key failures both record the
	// all-keys reason; any later manual channel disable replaces it.
	disabled := channel.Status == common.ChannelStatusManuallyDisabled || channel.Status == common.ChannelStatusAutoDisabled
	if !disabled || !hasEnabledMultiKey(channel) {
		return
	}
	info := channel.GetOtherInfo()
	if info["status_reason"] != model.ChannelStatusReasonAllKeysDisabled {
		return
	}
	channel.Status = common.ChannelStatusEnabled
	info["status_reason"] = ""
	info["status_time"] = common.GetTimestamp()
	channel.SetOtherInfo(info)
}

// saveManagedKeyStatus runs change on the stored multi-key channel and writes
// the key statuses, channel status and status reason it leaves. A change
// another writer, on any node, makes to other_info meanwhile, such as a
// balance query, is kept.
func saveManagedKeyStatus(channelID int, change func(stored *model.Channel) error) error {
	statusChanged, enabled := false, false
	written, err := model.UpdateChannelOtherInfo(channelID, func(stored *model.Channel) (map[string]any, error) {
		status := stored.Status
		if err := change(stored); err != nil {
			return nil, err
		}
		statusChanged, enabled = stored.Status != status, stored.Status == common.ChannelStatusEnabled
		return map[string]any{"status": stored.Status, "channel_info": stored.ChannelInfo}, nil
	})
	if err != nil || !written {
		return err
	}
	model.BumpSyncTopic(model.SyncTopicChannels)
	if statusChanged {
		return model.UpdateAbilityStatus(channelID, enabled)
	}
	return nil
}

func applyChannelStatusFilter(query *gorm.DB, statusFilter int) *gorm.DB {
	if statusFilter == common.ChannelStatusEnabled {
		return query.Where("status = ?", common.ChannelStatusEnabled)
	}
	if statusFilter == 0 {
		return query.Where("status != ?", common.ChannelStatusEnabled)
	}
	return query
}

func buildChannelListQuery(group string, statusFilter int, typeFilter int, limitFilter string, statDate int64) *gorm.DB {
	query := model.DB.Model(&model.Channel{})
	query = model.ApplyChannelGroupFilter(query, group)
	query = applyChannelStatusFilter(query, statusFilter)
	if typeFilter >= 0 {
		query = query.Where("type = ?", typeFilter)
	}
	// 每日上限筛选与分页/计数走同一个构造点，因此列表数据、总数与 Tag 模式三条路径
	// 天然一致。见 docs/design/channel-daily-quota-limit.md §9.4。
	query = model.ApplyChannelLimitFilter(query, limitFilter, statDate)
	return query
}

// channelDailyStatDate 返回当前配置时区下的今日 StatDate，供筛选、排序与用量回填共用。
func channelDailyStatDate() int64 {
	setting := operation_setting.GetChannelDailyLimitSnapshot()
	return operation_setting.ChannelDailyLimitStatDate(time.Now().Unix(), setting.Timezone)
}

// fillChannelDailyUsage 为配置了每日上限的渠道批量回填用量：今日上游消耗，限时恢复模式再加
// 本轮上游消耗与预计恢复时刻。
//
// 本页没有任何配置了上限的渠道时直接跳过，不发起查询——绝大多数部署都不会启用本功能，
// 不该为此多打一次库。
func fillChannelDailyUsage(channels []*model.Channel, statDate int64) {
	if len(channels) == 0 || statDate <= 0 {
		return
	}
	ids := make([]int, 0, len(channels))
	var periodKeys []model.ChannelPeriodKey
	for _, ch := range channels {
		if ch == nil || ch.DailyQuotaLimit <= 0 {
			continue
		}
		ids = append(ids, ch.Id)
		if ch.IsDailyLimitTimed() {
			periodKeys = append(periodKeys, model.ChannelPeriodKey{ChannelId: ch.Id, PeriodStart: ch.DailyLimitPeriodStart})
		}
	}
	if len(ids) == 0 {
		return
	}
	rows, err := model.GetChannelDailyUsages(statDate, ids)
	if err != nil {
		// 展示性数据，失败不影响列表本身。
		common.SysError("failed to load channel daily usage: " + err.Error())
		return
	}
	periodRows, err := model.GetChannelLimitPeriodUsages(periodKeys)
	if err != nil {
		common.SysError("failed to load channel limit period usage: " + err.Error())
		periodRows = nil
	}
	for _, ch := range channels {
		if ch == nil || ch.DailyQuotaLimit <= 0 {
			continue
		}
		view := &model.ChannelDailyUsageView{
			StatDate:       statDate,
			LimitQuota:     ch.DailyQuotaLimit,
			RecoverMinutes: ch.DailyLimitRecoverMinutes,
		}
		if row := rows[ch.Id]; row != nil {
			view.CostQuota = row.CostQuota
		}
		// 取渠道上的标记列：恢复或手动启用时会清零，展示不会停留在「已达上限」。
		view.DisabledAt = ch.DailyLimitDisabledAt
		if ch.IsDailyLimitTimed() {
			view.PeriodStart = ch.DailyLimitPeriodStart
			view.PeriodCostQuota = periodRows[model.ChannelPeriodKey{ChannelId: ch.Id, PeriodStart: ch.DailyLimitPeriodStart}]
			if ch.Status == common.ChannelStatusAutoDisabled && ch.DailyLimitDisabledAt > 0 {
				view.RecoverAt = ch.DailyLimitDisabledAt + int64(ch.DailyLimitRecoverMinutes)*60
			}
		}
		ch.DailyUsage = view
	}
}

func GetChannelOps(c *gin.Context) {
	snapshot := model.CurrentRequestPolicy()
	automaticDisable, source := snapshot.AutoDisable, "global"
	if value, present := c.GetQuery("auto_ban"); present {
		autoBan, err := strconv.ParseBool(value)
		if err != nil {
			common.ApiError(c, err)
			return
		}
		automaticDisable = snapshot.AutoDisable && autoBan
		if snapshot.AutoDisable {
			source = "global_and_channel"
			if !autoBan {
				source = "channel"
			}
		}
	}
	common.ApiSuccess(c, gin.H{
		"retry_times":    snapshot.RetryTimes,
		"request_policy": gin.H{"automatic_disable": automaticDisable, "source": source},
	})
}

func GetChannelDefaultBaseURLs(c *gin.Context) {
	baseURLs := make(map[int]string)
	for channelType, baseURL := range constant.ChannelBaseURLs {
		if baseURL != "" {
			baseURLs[channelType] = baseURL
		}
	}
	common.ApiSuccess(c, baseURLs)
}

func GetAllChannels(c *gin.Context) {
	pageInfo := common.GetPageQuery(c)
	channelData := make([]*model.Channel, 0)
	idSort, _ := strconv.ParseBool(c.Query("id_sort"))
	enableTagMode, _ := strconv.ParseBool(c.Query("tag_mode"))
	statDate := channelDailyStatDate()
	sortOptions := model.NewChannelSortOptions(c.Query("sort_by"), c.Query("sort_order"), idSort)
	// Tag 模式下不支持按每日用量排序：先分页 Tag 再查子渠道，对子渠道排序改变不了
	// Tag 本身的顺序。StatDate 置 0 即回退到默认排序。
	if !enableTagMode {
		sortOptions.StatDate = statDate
	}
	limitFilter := model.NormalizeChannelLimitFilter(c.Query("limit_filter"))
	groupFilter := model.NormalizeChannelGroupFilter(c.Query("group"))
	statusParam := c.Query("status")
	// statusFilter: -1 all, 1 enabled, 0 disabled (include auto & manual)
	statusFilter := parseStatusFilter(statusParam)
	// type filter
	typeStr := c.Query("type")
	typeFilter := -1
	if typeStr != "" {
		if t, err := strconv.Atoi(typeStr); err == nil {
			typeFilter = t
		}
	}

	var total int64

	if enableTagMode {
		tags, err := model.GetPaginatedChannelTags(buildChannelListQuery(groupFilter, statusFilter, typeFilter, limitFilter, statDate), pageInfo.GetStartIdx(), pageInfo.GetPageSize())
		if err != nil {
			common.SysError(common.LogText("failed to get paginated tags: %s", err.Error()))
			common.ApiErrorT(c, "Failed to fetch tags. Please try again later")
			return
		}
		total, err = model.CountChannelTags(buildChannelListQuery(groupFilter, statusFilter, typeFilter, limitFilter, statDate))
		if err != nil {
			common.SysError(common.LogText("failed to count tags: %s", err.Error()))
			common.ApiErrorT(c, "Failed to count tags. Please try again later")
			return
		}
		for _, tag := range tags {
			if tag == nil || *tag == "" {
				continue
			}
			var tagChannels []*model.Channel
			err := sortOptions.Apply(buildChannelListQuery(groupFilter, statusFilter, typeFilter, limitFilter, statDate).Where("tag = ?", *tag)).
				Omit("key").
				Find(&tagChannels).Error
			if err != nil {
				common.SysError(common.LogText("failed to get channels by tag: %s", err.Error()))
				common.ApiErrorT(c, "Failed to fetch channels with this tag. Please try again later")
				return
			}
			channelData = append(channelData, tagChannels...)
		}
	} else {
		if err := buildChannelListQuery(groupFilter, statusFilter, typeFilter, limitFilter, statDate).Count(&total).Error; err != nil {
			common.SysError(common.LogText("failed to count channels: %s", err.Error()))
			common.ApiErrorT(c, "Failed to count channels. Please try again later")
			return
		}

		err := sortOptions.Apply(buildChannelListQuery(groupFilter, statusFilter, typeFilter, limitFilter, statDate)).
			Limit(pageInfo.GetPageSize()).
			Offset(pageInfo.GetStartIdx()).
			Omit("key").
			Find(&channelData).Error
		if err != nil {
			common.SysError(common.LogText("failed to get channels: %s", err.Error()))
			common.ApiErrorT(c, "Failed to fetch channels. Please try again later")
			return
		}
	}

	for _, datum := range channelData {
		clearChannelInfo(datum)
		// 列表响应同样脱敏账号余额 Token：setting 字段会随渠道序列化返回，
		// 不在此处掩码则任何能看渠道列表的管理员都能从响应里拿到原始 Token。
		sanitizeChannelSensitiveSettingsForDisplay(datum)
	}

	// 批量从 Redis 拉取账号余额，Pipeline 单次往返，失败静默降级
	if len(channelData) > 0 {
		ids := make([]int, 0, len(channelData))
		for _, ch := range channelData {
			ids = append(ids, ch.Id)
		}
		balances := model.BatchGetChannelAccountBalance(ids)
		for _, ch := range channelData {
			if b, ok := balances[ch.Id]; ok {
				ch.AccountBalance = b
			}
			ch.AccountBalanceConfigured = isChannelAccountBalanceConfigured(ch)
		}
	}

	fillChannelDailyUsage(channelData, statDate)
	fillChannelCostMonitors(channelData)

	// 类型统计沿用原有口径（不受类型筛选影响），但要跟随其余筛选条件。
	countQuery := buildChannelListQuery(groupFilter, statusFilter, -1, limitFilter, statDate)
	var results []struct {
		Type  int64
		Count int64
	}
	if err := countQuery.Select("type, count(*) as count").Group("type").Find(&results).Error; err != nil {
		common.SysError(common.LogText("failed to count channel types: %s", err.Error()))
		common.ApiErrorT(c, "Failed to count channel types. Please try again later")
		return
	}
	typeCounts := make(map[int64]int64)
	for _, r := range results {
		typeCounts[r.Type] = r.Count
	}
	common.ApiSuccess(c, gin.H{
		"items":       channelData,
		"total":       total,
		"page":        pageInfo.GetPage(),
		"page_size":   pageInfo.GetPageSize(),
		"type_counts": typeCounts,
	})
	return
}

func buildFetchModelsHeaders(channel *model.Channel, key string) (http.Header, error) {
	var headers http.Header
	switch channel.Type {
	case constant.ChannelTypeAnthropic:
		headers = GetClaudeAuthHeader(key)
	default:
		headers = GetAuthHeader(key)
	}

	if err := applyFetchModelsHeaderOverrides(channel, key, headers); err != nil {
		return nil, err
	}
	return headers, nil
}

func applyFetchModelsHeaderOverrides(channel *model.Channel, key string, headers http.Header) error {
	info := &relaycommon.RelayInfo{
		IsChannelTest: true,
		ChannelMeta: &relaycommon.ChannelMeta{
			ApiKey:          key,
			HeadersOverride: channel.GetHeaderOverride(),
		},
	}
	overrides, err := relaychannel.ResolveHeaderOverride(info, nil)
	if err != nil {
		return err
	}
	for name, value := range overrides {
		headers.Set(name, value)
	}

	return nil
}

func FetchUpstreamModels(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ApiError(c, err)
		return
	}

	channel, err := model.GetChannelById(id, true)
	if err != nil {
		common.ApiError(c, err)
		return
	}

	ids, err := fetchChannelUpstreamModelIDs(channel)
	if err != nil {
		common.ApiErrorT(c, "Failed to fetch models: {{error}}", map[string]any{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    ids,
	})
}

func FixChannelsAbilities(c *gin.Context) {
	success, fails, err := model.FixAbility()
	if err != nil {
		common.ApiError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data": gin.H{
			"success": success,
			"fails":   fails,
		},
	})
}

func SearchChannels(c *gin.Context) {
	keyword := c.Query("keyword")
	group := c.Query("group")
	modelKeyword := c.Query("model")
	statusParam := c.Query("status")
	statusFilter := parseStatusFilter(statusParam)
	idSort, _ := strconv.ParseBool(c.Query("id_sort"))
	enableTagMode, _ := strconv.ParseBool(c.Query("tag_mode"))
	statDate := channelDailyStatDate()
	limitFilter := model.NormalizeChannelLimitFilter(c.Query("limit_filter"))
	sortOptions := model.NewChannelSortOptions(c.Query("sort_by"), c.Query("sort_order"), idSort)
	if !enableTagMode {
		sortOptions.StatDate = statDate
	}
	typeParam := c.Query("type")
	typeFilter := -1
	if typeParam != "" {
		if tp, err := strconv.Atoi(typeParam); err == nil {
			typeFilter = tp
		}
	}

	page, _ := strconv.Atoi(c.DefaultQuery("p", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", "20"))
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 20
	}

	pagedData, total, typeCounts, err := model.SearchChannelPage(c.Request.Context(), model.ChannelSearchOptions{
		Keyword: keyword, Group: group, Model: modelKeyword, LimitFilter: limitFilter,
		Status: statusFilter, Type: typeFilter, Page: page, PageSize: pageSize,
		TagMode: enableTagMode, StatDate: statDate, Sort: sortOptions,
	})
	if err != nil {
		logger.LogError(c, "channel search failed: "+err.Error())
		common.ApiErrorI18n(c, "channel.get_list_failed")
		return
	}

	for _, datum := range pagedData {
		clearChannelInfo(datum)
		// 搜索结果同样脱敏账号余额 Token（setting 字段随渠道序列化返回）。
		sanitizeChannelSensitiveSettingsForDisplay(datum)
	}

	if len(pagedData) > 0 {
		ids := make([]int, 0, len(pagedData))
		for _, ch := range pagedData {
			ids = append(ids, ch.Id)
		}
		balances := model.BatchGetChannelAccountBalance(ids)
		for _, ch := range pagedData {
			if b, ok := balances[ch.Id]; ok {
				ch.AccountBalance = b
			}
			ch.AccountBalanceConfigured = isChannelAccountBalanceConfigured(ch)
		}
	}

	// 搜索结果同样回填今日用量：否则「每日上限」筛选在搜索下能生效，列表里却看不到
	// 今日用量那一行，同一个功能在两条路径上表现不一致。
	fillChannelDailyUsage(pagedData, statDate)
	fillChannelCostMonitors(pagedData)

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data": gin.H{
			"items":       pagedData,
			"total":       total,
			"type_counts": typeCounts,
		},
	})
	return
}

func GetChannel(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	channel, err := model.GetChannelById(id, false)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if channel != nil {
		clearChannelInfo(channel)
		sanitizeChannelSensitiveSettingsForDisplay(channel)
		// 编辑表单需要数据库中的成本版本，不能使用可能滞后的结算缓存。
		config, configErr := model.GetChannelCostConfig(channel.Id)
		if configErr != nil {
			logger.LogError(c, "failed to read channel cost config: "+configErr.Error())
			common.ApiErrorI18n(c, i18n.MsgRetryLater)
			return
		}
		channel.CostRatio = &config.CostRatio
		channel.CostRevision = &config.Revision
		monitor, monitorErr := model.GetChannelCostMonitor(channel.Id)
		if monitorErr != nil {
			logger.LogError(c, "failed to read channel cost monitor: "+monitorErr.Error())
			common.ApiErrorI18n(c, i18n.MsgRetryLater)
			return
		}
		if monitor == nil {
			monitor = defaultChannelCostMonitor(channel)
		}
		channel.CostMonitor = monitor
		channel.AccountBalanceConfigured = isChannelAccountBalanceConfigured(channel)
		if balance, berr := model.GetChannelAccountBalance(channel.Id); berr == nil {
			channel.AccountBalance = balance
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    channel,
	})
	return
}

// GetChannelKey 获取渠道密钥（仅 Root 可调用）
func GetChannelKey(c *gin.Context) {
	channelId, err := strconv.Atoi(c.Param("id"))
	if err != nil || channelId <= 0 {
		common.ApiErrorT(c, "Invalid channel ID")
		return
	}

	// 获取渠道信息（包含密钥）
	channel, err := model.GetChannelById(channelId, true)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		common.ApiErrorT(c, "Channel does not exist")
		return
	}
	if err != nil {
		writeSecurityOperationError(c, err)
		return
	}

	// 记录操作审计日志（高危：查看渠道密钥）
	recordManageAudit(c, "channel.key_view", map[string]any{
		"id":   channelId,
		"name": channel.Name,
	})

	// 返回渠道密钥
	// A plugin credential shows as its summary, never its secrets.
	common.ApiSuccessT(c, "Fetched successfully", map[string]any{
		"key": jsplugin.RedactCredentialLines(channel.Key),
	})
}

// maxTaskExtendPluginKeys bounds the plugins one New API channel can be
// extended with; it comfortably covers every built-in and installed plugin.
const maxTaskExtendPluginKeys = 32

// normalizePluginConfig validates the plugin config in the channel's settings
// and stores it as the schema reads it: declared properties only, defaults
// left to the read. It keeps the plugin_routes entries that switch a relay
// route of the plugin away from its default.
func normalizePluginConfig(channel *model.Channel, plugin *jsplugin.LoadedPlugin) error {
	otherSettings := channel.GetOtherSettings()
	config, err := plugin.ValidateChannelConfig(otherSettings.PluginConfig)
	if err != nil {
		return common.NewMessage("Invalid plugin config: {{error}}", map[string]any{"error": err.Error()})
	}
	if plugin.Meta.ChannelConfig == nil || string(config) == "{}" {
		config = nil
	}
	routes := plugin.Meta.NormalizeRouteToggles(otherSettings.PluginRoutes)
	if !bytes.Equal(config, otherSettings.PluginConfig) || !maps.Equal(routes, otherSettings.PluginRoutes) {
		otherSettings.PluginConfig = config
		otherSettings.PluginRoutes = routes
		channel.SetOtherSettings(otherSettings)
	}
	return nil
}

// validateChannel 通用的渠道校验函数
func validateChannel(channel *model.Channel, isAdd bool) error {
	if channel == nil {
		return fmt.Errorf("channel cannot be empty")
	}

	// 校验 channel settings
	if err := channel.ValidateSettings(); err != nil {
		return common.NewMessage("Invalid channel settings format: {{error}}", map[string]any{"error": err.Error()})
	}
	if channel.Type == constant.ChannelTypeTaskPlugin {
		pluginKey := strings.TrimSpace(channel.GetSetting().TaskPluginKey)
		if pluginKey == "" {
			return fmt.Errorf("task plugin key is required")
		}
		if len(pluginKey) > 30 {
			return fmt.Errorf("task plugin key must not exceed 30 characters")
		}
		plugin, ok := jsplugin.DefaultRegistry.Get(pluginKey)
		if !ok {
			return fmt.Errorf("task plugin %q is not registered", pluginKey)
		}
		if !plugin.Meta.HasTaskPart() && !plugin.Meta.HasProviderPart() {
			return common.NewMessage("Plugin {{plugin}} only processes requests and cannot be a channel type", map[string]any{"plugin": pluginKey})
		}
		if channel.BaseURL == nil || strings.TrimSpace(*channel.BaseURL) == "" {
			// The plugin default is persisted onto the channel instead of being
			// resolved per request, so the destination host stays an auditable
			// channel property that only an administrator edit can change.
			if plugin.Meta.BaseURL == "" {
				return fmt.Errorf("base URL is required for task plugin channels")
			}
			defaultBaseURL := plugin.Meta.BaseURL
			channel.BaseURL = &defaultBaseURL
		}
		if err := normalizePluginConfig(channel, plugin); err != nil {
			return err
		}
	}

	setting := channel.GetSetting()
	if len(setting.RequestPlugins) > 0 {
		saved := map[string]bool{}
		for _, instance := range request_plugin_setting.GetInstances() {
			saved[instance.ID] = true
		}
		bound := make(map[string]bool, len(setting.RequestPlugins))
		for _, id := range setting.RequestPlugins {
			if !saved[id] {
				return common.NewMessage("Request plugin instance {{id}} does not exist", map[string]any{"id": id})
			}
			if bound[id] {
				return common.NewMessage("Request plugin instance {{id}} is bound more than once", map[string]any{"id": id})
			}
			bound[id] = true
		}
	}
	if channel.Type != constant.ChannelTypeNewAPI && len(setting.TaskExtendPluginKeys) > 0 {
		return fmt.Errorf("task_extend_plugin_keys is only supported on New API channels")
	}
	if channel.Type == constant.ChannelTypeNewAPI {
		if len(setting.TaskExtendPluginKeys) > maxTaskExtendPluginKeys {
			return fmt.Errorf("task_extend_plugin_keys must not exceed %d plugins", maxTaskExtendPluginKeys)
		}
		// The single key stays valid on a New API channel, so both bindings are
		// checked as one set.
		keys := setting.TaskExtendPluginKeys
		if setting.TaskPluginKey != "" {
			keys = append([]string{setting.TaskPluginKey}, keys...)
		}
		bound := make(map[string]struct{}, len(keys))
		for _, key := range keys {
			if key == "" || key != strings.TrimSpace(key) {
				return fmt.Errorf("task plugin key %q is invalid", key)
			}
			if len(key) > 30 {
				return fmt.Errorf("task plugin key must not exceed 30 characters")
			}
			if _, duplicate := bound[key]; duplicate {
				return fmt.Errorf("task plugin %q is bound more than once", key)
			}
			plugin, ok := jsplugin.DefaultRegistry.Get(key)
			if !ok {
				return fmt.Errorf("task plugin %q is not registered", key)
			}
			if !plugin.Meta.SupportsUpstream(jsplugin.UpstreamKindNewAPI) {
				return fmt.Errorf("task plugin %q does not support a New API upstream and cannot be bound to a New API channel", key)
			}
			bound[key] = struct{}{}
		}
	}

	if channel.Type == constant.ChannelTypeNewAPI && strings.TrimSpace(channel.GetBaseURL()) == "" {
		return fmt.Errorf("New API channel base URL cannot be empty")
	}
	if channel.Type == constant.ChannelTypeVLLM && strings.TrimSpace(channel.GetBaseURL()) == "" {
		return fmt.Errorf("vLLM channel base URL cannot be empty")
	}
	if channel.Type == constant.ChannelTypeSGLang && strings.TrimSpace(channel.GetBaseURL()) == "" {
		return fmt.Errorf("SGLang channel base URL cannot be empty")
	}

	// 如果是添加操作，检查 channel 和 key 是否为空
	if isAdd {
		// A channel of a plugin that logs in may start without a key.
		if channel.Key == "" && !service.ChannelSupportsPluginLogin(channel) {
			return fmt.Errorf("channel cannot be empty")
		}
		if err := service.CheckSubmittedPluginCredentials(channel.Type, channel.GetSetting().TaskPluginKey, channel.Key, ""); err != nil {
			return err
		}

		// 检查模型名称长度是否超过 255
		for _, m := range channel.GetModels() {
			if len(m) > 255 {
				return common.NewMessage("Model name is too long: {{model}}", map[string]any{"model": m})
			}
		}
	}

	// VertexAI 特殊校验
	if channel.Type == constant.ChannelTypeVertexAi {
		if channel.Other == "" {
			return common.NewMessage("Deployment region cannot be empty")
		}

		regionMap, err := common.StrToMap(channel.Other)
		if err != nil {
			return common.NewMessage("Deployment region must be valid JSON, for example {{example}}", map[string]any{"example": `{"default": "us-central1", "region2": "us-east1"}`})
		}

		if regionMap["default"] == nil {
			return common.NewMessage("Deployment region must include a default field")
		}

		switch channel.GetOtherSettings().VertexAPIVersion {
		case "", "v1", "v1beta1":
		default:
			return common.NewMessage("Vertex AI API version must be v1 or v1beta1")
		}
	}

	// Codex OAuth key validation (optional, only when JSON object is provided)
	if channel.Type == constant.ChannelTypeCodex {
		trimmedKey := strings.TrimSpace(channel.Key)
		if isAdd || trimmedKey != "" {
			if !strings.HasPrefix(trimmedKey, "{") {
				return fmt.Errorf("Codex key must be a valid JSON object")
			}
			var keyMap map[string]any
			if err := common.Unmarshal([]byte(trimmedKey), &keyMap); err != nil {
				return fmt.Errorf("Codex key must be a valid JSON object")
			}
			if v, ok := keyMap["access_token"]; !ok || v == nil || strings.TrimSpace(fmt.Sprintf("%v", v)) == "" {
				return fmt.Errorf("Codex key JSON must include access_token")
			}
			if v, ok := keyMap["account_id"]; !ok || v == nil || strings.TrimSpace(fmt.Sprintf("%v", v)) == "" {
				return fmt.Errorf("Codex key JSON must include account_id")
			}
		}
	}

	return nil
}

func RefreshCodexChannelCredential(c *gin.Context) {
	channelId, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ApiError(c, fmt.Errorf("invalid channel id: %w", err))
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), 10*time.Second)
	defer cancel()

	oauthKey, ch, err := service.RefreshCodexChannelCredential(ctx, channelId, service.CodexCredentialRefreshOptions{ResetCaches: true})
	if err != nil {
		common.SysError(common.LogText("failed to refresh codex channel credential: %s", err.Error()))
		common.ApiErrorT(c, "Failed to refresh credentials. Please try again later")
		return
	}

	model.RequestAuditChanges(c).Add(model.AuditTarget("channel", ch.Id, ch.Name), model.AuditFields{"key": false}, model.AuditFields{"key": true})
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "refreshed",
		"data": gin.H{
			"expires_at":   oauthKey.Expired,
			"last_refresh": oauthKey.LastRefresh,
			"account_id":   oauthKey.AccountID,
			"email":        oauthKey.Email,
			"channel_id":   ch.Id,
			"channel_type": ch.Type,
			"channel_name": ch.Name,
		},
	})
}

type AddChannelRequest struct {
	Mode                      string                `json:"mode"`
	MultiKeyMode              constant.MultiKeyMode `json:"multi_key_mode"`
	BatchAddSetKeyPrefix2Name bool                  `json:"batch_add_set_key_prefix_2_name"`
	Channel                   *model.Channel        `json:"channel"`
}

func getVertexArrayKeys(keys string) ([]string, []int, error) {
	if keys == "" {
		return nil, nil, nil
	}
	var keyArray []any
	err := common.Unmarshal([]byte(keys), &keyArray)
	if err != nil {
		return nil, nil, common.NewMessage("Batch-adding Vertex AI keys requires a JSON array, for example {{example}}. Check the input: {{error}}", map[string]any{"example": "[{key1}, {key2}...]", "error": err.Error()})
	}
	cleanKeys := make([]string, 0, len(keyArray))
	inputIndices := make([]int, 0, len(keyArray))
	for i, key := range keyArray {
		var keyStr string
		switch v := key.(type) {
		case string:
			keyStr = strings.TrimSpace(v)
		default:
			bytes, err := common.Marshal(v)
			if err != nil {
				return nil, nil, common.NewMessage("Failed to encode Vertex AI key JSON: {{error}}", map[string]any{"error": err.Error()})
			}
			keyStr = string(bytes)
		}
		if keyStr != "" {
			cleanKeys = append(cleanKeys, keyStr)
			inputIndices = append(inputIndices, i)
		}
	}
	if len(cleanKeys) == 0 {
		return nil, nil, common.NewMessage("Vertex AI keys for batch adding cannot be empty")
	}
	return cleanKeys, inputIndices, nil
}

func AddChannel(c *gin.Context) {
	addChannelRequest := AddChannelRequest{}
	err := c.ShouldBindJSON(&addChannelRequest)
	if err != nil {
		common.ApiError(c, err)
		return
	}

	if addChannelRequest.Channel != nil {
		addChannelRequest.Channel.CostMonitorDisabledAt = 0
		addChannelRequest.Channel.CostMonitor = nil
		addChannelRequest.Channel.CostRevision = nil
		if err := addChannelRequest.Channel.PreserveStreamValidationSetting(&model.Channel{}); err != nil {
			logger.LogError(c, "invalid channel stream validation setting: "+err.Error())
			common.ApiErrorI18n(c, i18n.MsgInvalidParams)
			return
		}
		if err := addChannelRequest.Channel.PreserveProbeSetting(nil); err != nil {
			logger.LogError(c, "invalid channel probe setting: "+err.Error())
			common.ApiErrorI18n(c, i18n.MsgInvalidParams)
			return
		}
	}

	// 每日上限先单独校验，好让报错是翻译过的而不是裸 i18n key（见函数注释）。
	if !validateChannelDailyLimitI18n(c, addChannelRequest.Channel) {
		return
	}
	// Binding a plugin needs the same permission on a New API channel as the
	// type-62 channel dedicated to it.
	if addChannelRequest.Channel != nil &&
		(addChannelRequest.Channel.Type == constant.ChannelTypeTaskPlugin || len(addChannelRequest.Channel.GetSetting().TaskPluginBindings()) > 0) &&
		!middleware.RequirePATPermission(c, authz.TaskPluginBind) {
		c.JSON(http.StatusOK, gin.H{
			"success": false,
			"message": "task plugin channels require the task_plugin.bind permission",
		})
		return
	}

	baseURLFromPluginDefault := addChannelRequest.Channel != nil &&
		addChannelRequest.Channel.Type == constant.ChannelTypeTaskPlugin &&
		(addChannelRequest.Channel.BaseURL == nil || strings.TrimSpace(*addChannelRequest.Channel.BaseURL) == "")
	// 使用统一的校验函数
	if err := validateChannel(addChannelRequest.Channel, true); err != nil {
		common.ApiError(c, err)
		return
	}
	if err := checkPluginChannelKeys(c, addChannelRequest.Channel, addChannelRequest.Channel.Key, ""); err != nil {
		common.ApiError(c, err)
		return
	}

	// A channel of a plugin that logs in may start without a key and wait for
	// a login; batch mode makes one channel per key, so it still needs keys.
	keyless := strings.TrimSpace(addChannelRequest.Channel.Key) == "" && service.ChannelSupportsPluginLogin(addChannelRequest.Channel)
	if keyless && addChannelRequest.Mode == "batch" {
		common.ApiError(c, fmt.Errorf("channel cannot be empty"))
		return
	}

	addChannelRequest.Channel.CreatedTime = common.GetTimestamp()
	// 限时恢复模式从创建时刻开启第一轮；客户端传入的轮次与禁用标记一律不采信。
	addChannelRequest.Channel.NormalizeDailyLimitRecovery(addChannelRequest.Channel.CreatedTime)
	addChannelRequest.Channel.DailyLimitDisabledAt = 0
	addChannelRequest.Channel.DailyLimitDisabledDate = 0
	keys := make([]string, 0)
	inputIndices := make([]int, 0)
	switch addChannelRequest.Mode {
	case "multi_to_single":
		addChannelRequest.Channel.ChannelInfo.IsMultiKey = true
		addChannelRequest.Channel.ChannelInfo.MultiKeyMode = addChannelRequest.MultiKeyMode
		if addChannelRequest.Channel.Type == constant.ChannelTypeVertexAi && addChannelRequest.Channel.GetOtherSettings().VertexKeyType != dto.VertexKeyTypeAPIKey {
			array, indices, err := getVertexArrayKeys(addChannelRequest.Channel.Key)
			if err != nil {
				common.ApiError(c, err)
				return
			}
			addChannelRequest.Channel.ChannelInfo.MultiKeySize = len(array)
			addChannelRequest.Channel.Key = strings.Join(array, "\n")
			inputIndices = indices
		} else {
			cleanKeys := make([]string, 0)
			for i, key := range strings.Split(addChannelRequest.Channel.Key, "\n") {
				if key == "" {
					continue
				}
				key = strings.TrimSpace(key)
				cleanKeys = append(cleanKeys, key)
				inputIndices = append(inputIndices, i)
			}
			addChannelRequest.Channel.ChannelInfo.MultiKeySize = len(cleanKeys)
			addChannelRequest.Channel.Key = strings.Join(cleanKeys, "\n")
		}
		keys = []string{addChannelRequest.Channel.Key}
	case "batch":
		if addChannelRequest.Channel.Type == constant.ChannelTypeVertexAi && addChannelRequest.Channel.GetOtherSettings().VertexKeyType != dto.VertexKeyTypeAPIKey {
			// multi json
			keys, inputIndices, err = getVertexArrayKeys(addChannelRequest.Channel.Key)
			if err != nil {
				common.ApiError(c, err)
				return
			}
		} else {
			keys = strings.Split(addChannelRequest.Channel.Key, "\n")
			for i := range keys {
				inputIndices = append(inputIndices, i)
			}
		}
	case "single":
		keys = []string{addChannelRequest.Channel.Key}
		inputIndices = []int{0}
	default:
		common.ApiErrorT(c, "Unsupported add mode")
		return
	}

	channels := make([]model.Channel, 0, len(keys))
	channelInputIndices := make([][]int, 0, len(keys))
	for i, key := range keys {
		if key == "" {
			continue
		}
		localChannel := addChannelRequest.Channel
		localChannel.Key = key
		if addChannelRequest.BatchAddSetKeyPrefix2Name && len(keys) > 1 {
			keyPrefix := localChannel.Key
			if len(localChannel.Key) > 8 {
				keyPrefix = localChannel.Key[:8]
			}
			localChannel.Name = fmt.Sprintf("%s %s", localChannel.Name, keyPrefix)
		}
		channels = append(channels, *localChannel)
		if addChannelRequest.Mode == "multi_to_single" {
			channelInputIndices = append(channelInputIndices, inputIndices)
		} else {
			channelInputIndices = append(channelInputIndices, []int{inputIndices[i]})
		}
	}
	if keyless && len(channels) == 0 {
		addChannelRequest.Channel.Key = ""
		service.PluginLoginNeededStatus(addChannelRequest.Channel)
		channels = append(channels, *addChannelRequest.Channel)
		channelInputIndices = append(channelInputIndices, nil)
	}
	if c.GetBool("use_access_token") && (len(channels) > 100 || addChannelRequest.BatchAddSetKeyPrefix2Name) {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	err = model.BatchInsertChannels(channels, c.GetInt("id"))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	model.InitChannelCache()
	// 新渠道可能带着每日上限，本节点立即刷新快照，不等下一个 flush 周期。
	service.RefreshChannelDailyLimitConfigs()
	service.ResetProxyClientCache()
	createAudit := map[string]any{
		"name":  addChannelRequest.Channel.Name,
		"type":  addChannelRequest.Channel.Type,
		"count": len(channels),
	}
	if baseURLFromPluginDefault {
		createAudit["base_url_source"] = "plugin_default"
	}
	changes := model.RequestAuditChanges(c)
	for i := range channels[:min(len(channels), 100)] {
		snapshot := model.ChannelAuditSnapshot(&channels[i])
		name := channels[i].Name
		if addChannelRequest.BatchAddSetKeyPrefix2Name {
			// This name contains a key prefix. Keep only the credential-change
			// marker in history, never the derived name or key fragment.
			delete(snapshot, "name")
			name = ""
		}
		changes.Add(model.AuditTarget("channel", channels[i].Id, name), nil, snapshot)
	}
	if len(channels) > 100 {
		changes.Truncated = true
	}
	recordManageAudit(c, "channel.create", createAudit)
	ids := make([]int, len(channels))
	results := make([]gin.H, 0, len(inputIndices))
	for i, channel := range channels {
		ids[i] = channel.Id
		for _, inputIndex := range channelInputIndices[i] {
			results = append(results, gin.H{"input_index": inputIndex, "channel_id": channel.Id})
		}
	}
	data := gin.H{"ids": ids, "results": results}
	if len(ids) == 1 {
		data["id"] = ids[0]
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    data,
	})
	return
}

func DeleteChannel(c *gin.Context) {
	id, _ := strconv.Atoi(c.Param("id"))
	channelName := ""
	channelProxy := ""
	channelLookupFailed := false
	var auditBefore model.AuditFields
	existing, err := model.GetChannelById(id, true)
	if err == nil && existing != nil {
		auditBefore = model.ChannelAuditSnapshot(existing)
		delete(auditBefore, "key")
		channelName = existing.Name
		channelProxy = existing.GetSetting().Proxy
	} else {
		channelLookupFailed = true
	}
	channel := model.Channel{Id: id}
	err = channel.Delete(c.GetInt("admin_token_creator_id"))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if !channelLookupFailed {
		service.RevokeDeletedChannelCredentials([]*model.Channel{existing})
	}
	model.InitChannelCache()
	if channelLookupFailed {
		service.ResetProxyClientCache()
	} else {
		service.InvalidateProxyClient(channelProxy)
	}
	if auditBefore != nil {
		model.RequestAuditChanges(c).Add(model.AuditTarget("channel", id, channelName), auditBefore, nil)
	} else {
		model.RequestAuditChanges(c).Outcome = "unavailable"
	}
	recordManageAudit(c, "channel.delete", map[string]any{
		"id":   id,
		"name": channelName,
	})
	closeActiveChannelWebSockets([]int{id})
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
	})
	return
}

func DeleteDisabledChannel(c *gin.Context) {
	var ids []int
	if err := model.DB.Model(&model.Channel{}).
		Where("status = ? or status = ?", common.ChannelStatusAutoDisabled, common.ChannelStatusManuallyDisabled).
		Pluck("id", &ids).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	var revoked []*model.Channel
	if err := model.DB.Where("(status = ? or status = ?) AND type = ?", common.ChannelStatusAutoDisabled, common.ChannelStatusManuallyDisabled, constant.ChannelTypeTaskPlugin).
		Find(&revoked).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	rows, err := model.DeleteDisabledChannel(model.RequestAuditChanges(c))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	service.RevokeDeletedChannelCredentials(revoked)
	model.InitChannelCache()
	if rows > 0 {
		service.ResetProxyClientCache()
	}
	recordManageAudit(c, "channel.delete_disabled", map[string]any{
		"count": rows,
	})
	closeActiveChannelWebSockets(ids)
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    rows,
	})
	return
}

type ChannelTag struct {
	Tag            string  `json:"tag"`
	NewTag         *string `json:"new_tag"`
	Priority       *int64  `json:"priority"`
	Weight         *uint   `json:"weight"`
	ModelMapping   *string `json:"model_mapping"`
	Models         *string `json:"models"`
	Groups         *string `json:"groups"`
	ParamOverride  *string `json:"param_override"`
	HeaderOverride *string `json:"header_override"`
	// 每日金额上限：nil = 本次不修改；要清除上限必须显式传 0。
	DailyQuotaLimit          *int64 `json:"daily_quota_limit"`
	DailyLimitAutoRecover    *int   `json:"daily_limit_auto_recover"`
	DailyLimitRecoverMinutes *int   `json:"daily_limit_recover_minutes"`
}

func (t ChannelTag) dailyLimitEdit() model.DailyLimitEdit {
	return model.DailyLimitEdit{
		QuotaLimit:     t.DailyQuotaLimit,
		AutoRecover:    t.DailyLimitAutoRecover,
		RecoverMinutes: t.DailyLimitRecoverMinutes,
	}
}

func DisableTagChannels(c *gin.Context) {
	channelTag := ChannelTag{}
	err := c.ShouldBindJSON(&channelTag)
	if err != nil || channelTag.Tag == "" {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	channels, err := model.GetChannelsByTag(channelTag.Tag, false, false)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	ids := channelIDsFromChannels(channels)
	err = model.DisableChannelByTag(channelTag.Tag, model.RequestAuditChanges(c))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	model.InitChannelCache()
	recordManageAudit(c, "channel.tag_disable", map[string]any{
		"tag": channelTag.Tag,
	})
	closeActiveChannelWebSockets(ids)
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
	})
	return
}

func EnableTagChannels(c *gin.Context) {
	channelTag := ChannelTag{}
	err := c.ShouldBindJSON(&channelTag)
	if err != nil || channelTag.Tag == "" {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	err = model.EnableChannelByTag(channelTag.Tag, model.RequestAuditChanges(c))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	model.InitChannelCache()
	recordManageAudit(c, "channel.tag_enable", map[string]any{
		"tag": channelTag.Tag,
	})
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
	})
	return
}

func EditTagChannels(c *gin.Context) {
	channelTag := ChannelTag{}
	err := c.ShouldBindJSON(&channelTag)
	if err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if channelTag.Tag == "" {
		common.ApiErrorT(c, "Tag cannot be empty")
		return
	}
	// 每日金额上限与 param/header override 同属敏感字段，权限门槛一致。
	if (channelTag.ParamOverride != nil || channelTag.HeaderOverride != nil || !channelTag.dailyLimitEdit().IsEmpty()) &&
		!middleware.RequirePATPermission(c, authz.ChannelSensitiveWrite) {
		common.ApiErrorT(c, "Unauthorized, insufficient privileges")
		return
	}
	if edit := channelTag.dailyLimitEdit(); !edit.IsEmpty() {
		if err := edit.Validate(); err != nil {
			common.ApiErrorI18n(c, err.Error())
			return
		}
	}
	if channelTag.ParamOverride != nil {
		trimmed := strings.TrimSpace(*channelTag.ParamOverride)
		if trimmed != "" && !json.Valid([]byte(trimmed)) {
			common.ApiErrorT(c, "Parameter override must be valid JSON format")
			return
		}
		channelTag.ParamOverride = common.GetPointer[string](trimmed)
	}
	if channelTag.HeaderOverride != nil {
		trimmed := strings.TrimSpace(*channelTag.HeaderOverride)
		if trimmed != "" && !json.Valid([]byte(trimmed)) {
			common.ApiErrorT(c, "Header override must be valid JSON format")
			return
		}
		channelTag.HeaderOverride = common.GetPointer[string](trimmed)
	}
	// 在改名**之前**锁定这批渠道的 ID：EditChannelByTag 可能把标签改成一个已存在的
	// 名字，之后再按名字定位就会连带命中原本就叫那个名字的渠道。
	var taggedChannelIds []int
	if !channelTag.dailyLimitEdit().IsEmpty() {
		ids, idErr := model.GetChannelIdsByTag(channelTag.Tag)
		if idErr != nil {
			common.ApiError(c, idErr)
			return
		}
		taggedChannelIds = ids
	}
	err = model.EditChannelByTag(channelTag.Tag, channelTag.NewTag, channelTag.ModelMapping, channelTag.Models, channelTag.Groups, channelTag.Priority, channelTag.Weight, channelTag.ParamOverride, channelTag.HeaderOverride, model.RequestAuditChanges(c))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	// 每日上限单独走 map 更新：daily_quota_limit = 0 表示「清除上限」，
	// 而 EditChannelByTag 的 Updates(struct) 会忽略结构体零值。
	//
	// 按**改名前锁定的渠道 ID**更新，不能按新标签名更新：把 A 改名成一个已存在的 B
	// 之后，按 B 更新会把原本就属于 B 的渠道一起改掉，作用域凭空放大。
	if edit := channelTag.dailyLimitEdit(); !edit.IsEmpty() {
		if _, err := model.UpdateChannelDailyLimitByIds(taggedChannelIds, edit, model.RequestAuditChanges(c)); err != nil {
			common.ApiError(c, err)
			return
		}
		service.RefreshChannelDailyLimitConfigs()
	}
	model.InitChannelCache()
	// Record submitted field names without scanning the tagged channels or
	// claiming that every matched row changed. Never retain configuration values.
	submittedFields := make([]string, 0, 9)
	for field, submitted := range map[string]bool{
		"tag":             channelTag.NewTag != nil && *channelTag.NewTag != channelTag.Tag,
		"model_mapping":   channelTag.ModelMapping != nil,
		"models":          channelTag.Models != nil && *channelTag.Models != "",
		"group":           channelTag.Groups != nil && *channelTag.Groups != "",
		"priority":        channelTag.Priority != nil,
		"weight":          channelTag.Weight != nil,
		"param_override":  channelTag.ParamOverride != nil,
		"header_override": channelTag.HeaderOverride != nil,
		"daily_limit":     !channelTag.dailyLimitEdit().IsEmpty(),
	} {
		if submitted {
			submittedFields = append(submittedFields, field)
		}
	}
	slices.Sort(submittedFields)
	recordManageAudit(c, "channel.tag_edit", map[string]any{
		"tag":              channelTag.Tag,
		"submitted_fields": submittedFields,
	})
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
	})
	return
}

type ChannelBatch struct {
	Ids []int   `json:"ids"`
	Tag *string `json:"tag"`
}

func DeleteChannelBatch(c *gin.Context) {
	channelBatch := ChannelBatch{}
	err := c.ShouldBindJSON(&channelBatch)
	if err != nil || len(channelBatch.Ids) == 0 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	var revoked []*model.Channel
	query := model.DB.Where("id IN ? AND type = ?", channelBatch.Ids, constant.ChannelTypeTaskPlugin)
	if owner := c.GetInt("admin_token_creator_id"); owner > 0 {
		query = model.ChannelsCreatedBy(query, owner)
	}
	if err := query.Find(&revoked).Error; err != nil {
		common.ApiError(c, err)
		return
	}
	audit := model.RequestAuditChanges(c)
	before := audit.ObserveChannels(model.DB.Model(&model.Channel{}).Where("id IN ?", channelBatch.Ids))
	deletedCount, err := model.BatchDeleteChannels(channelBatch.Ids, c.GetInt("admin_token_creator_id"))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	service.RevokeDeletedChannelCredentials(revoked)
	model.InitChannelCache()
	if deletedCount > 0 {
		service.ResetProxyClientCache()
	}
	audit.ChannelWrites(before, nil)
	recordManageAudit(c, "channel.delete_batch", map[string]any{
		"count": deletedCount,
	})
	closeActiveChannelWebSockets(channelBatch.Ids)
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    deletedCount,
	})
	return
}

type PatchChannel struct {
	model.Channel
	MultiKeyMode *string `json:"multi_key_mode"`
	KeyMode      *string `json:"key_mode"` // 多key模式下密钥覆盖或者追加
}

type ChannelStatusRequest struct {
	Status int `json:"status"`
}

type ChannelStatusBatchRequest struct {
	Ids    []int `json:"ids"`
	Status int   `json:"status"`
}

func UpdateChannel(c *gin.Context) {
	channel := PatchChannel{}
	rawBody, err := c.GetRawData()
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if err := common.Unmarshal(rawBody, &channel); err != nil {
		common.ApiError(c, err)
		return
	}
	var requestData map[string]any
	if err := common.Unmarshal(rawBody, &requestData); err != nil {
		common.ApiError(c, err)
		return
	}
	if _, ok := requestData["status"]; ok {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	clearChannelReadOnlyFields(&channel, requestData)
	if err := channel.Channel.PreserveProbeSetting(nil); err != nil {
		logger.LogError(c, "invalid channel probe setting: "+err.Error())
		common.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}

	// 每日上限先单独校验，好让报错是翻译过的而不是裸 i18n key（见函数注释）。
	if !validateChannelDailyLimitI18n(c, &channel.Channel) {
		return
	}
	if channel.Type == constant.ChannelTypeTaskPlugin &&
		!middleware.RequirePATPermission(c, authz.TaskPluginBind) {
		c.JSON(http.StatusOK, gin.H{
			"success": false,
			"message": "task plugin channels require the task_plugin.bind permission",
		})
		return
	}

	baseURLFromPluginDefault := channel.Type == constant.ChannelTypeTaskPlugin &&
		(channel.BaseURL == nil || strings.TrimSpace(*channel.BaseURL) == "")
	// 使用统一的校验函数
	if err := validateChannel(&channel.Channel, false); err != nil {
		common.ApiError(c, err)
		return
	}
	// Preserve existing ChannelInfo to ensure multi-key channels keep correct state even if the client does not send ChannelInfo in the request.
	originChannel, err := model.GetChannelById(channel.Id, true)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	originProxy := originChannel.GetSetting().Proxy
	proxyChanged := false
	_, settingProvided := requestData["setting"]
	if settingProvided {
		newProxy, _ := service.NormalizeProxyURL(channel.GetSetting().Proxy)
		normalizedOriginProxy, originProxyErr := service.NormalizeProxyURL(originProxy)
		proxyChanged = originProxyErr != nil || normalizedOriginProxy != newProxy
	}
	// Changing which plugins a channel binds needs the bind permission on any
	// channel type; resubmitting an unchanged New API binding list does not, so
	// administrators without it can still edit the rest of a gateway channel.
	if settingProvided &&
		!slices.Equal(channel.GetSetting().TaskPluginBindings(), originChannel.GetSetting().TaskPluginBindings()) &&
		!middleware.RequirePATPermission(c, authz.TaskPluginBind) {
		c.JSON(http.StatusOK, gin.H{
			"success": false,
			"message": "task plugin channels require the task_plugin.bind permission",
		})
		return
	}

	preserveSensitiveChannelSettingsForUpdate(&channel.Channel, originChannel)
	if err := channel.Channel.PreserveStreamValidationSetting(originChannel); err != nil {
		logger.LogError(c, "invalid channel stream validation setting: "+err.Error())
		if errors.Is(err, model.ErrLegacyStreamValidationConflict) {
			common.ApiErrorI18n(c, i18n.MsgStreamValidationLegacyConflict)
			return
		}
		common.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}
	if err := channel.Channel.PreserveProbeSetting(originChannel); err != nil {
		logger.LogError(c, "invalid channel probe setting: "+err.Error())
		common.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}

	// Always copy the original ChannelInfo so that fields like IsMultiKey and MultiKeySize are retained.
	channel.ChannelInfo = originChannel.ChannelInfo

	if channelHasSensitiveChanges(&channel, originChannel, requestData) &&
		!middleware.RequirePATPermission(c, authz.ChannelSensitiveWrite) {
		common.ApiErrorT(c, "Unauthorized, insufficient privileges")
		return
	}

	// nextKey is the key the edit sets on a stored key: a submitted key replaces
	// it, and an empty one keeps it.
	nextKey := func(stored string) (string, error) { return channel.Key, nil }
	// 处理多key模式下的密钥追加/覆盖逻辑
	if channel.KeyMode != nil && *channel.KeyMode == "append" && channel.ChannelInfo.IsMultiKey {
		// 追加模式：将新密钥添加到现有密钥列表
		nextKey = func(stored string) (string, error) {
			if stored == "" {
				return channel.Key, nil
			}
			var newKeys []string
			var existingKeys []string

			// 解析现有密钥
			if strings.HasPrefix(strings.TrimSpace(stored), "[") {
				// JSON数组格式
				var arr []json.RawMessage
				if err := common.UnmarshalJsonStr(strings.TrimSpace(stored), &arr); err == nil {
					existingKeys = make([]string, len(arr))
					for i, v := range arr {
						existingKeys[i] = string(v)
					}
				}
			} else {
				// 换行分隔格式
				existingKeys = strings.Split(strings.Trim(stored, "\n"), "\n")
			}

			// 处理 Vertex AI 的特殊情况
			if channel.Type == constant.ChannelTypeVertexAi && channel.GetOtherSettings().VertexKeyType != dto.VertexKeyTypeAPIKey {
				// 尝试解析新密钥为JSON数组
				if strings.HasPrefix(strings.TrimSpace(channel.Key), "[") {
					array, _, err := getVertexArrayKeys(channel.Key)
					if err != nil {
						return "", common.NewMessage("Failed to parse appended keys: {{error}}", map[string]any{"error": err.Error()})
					}
					newKeys = array
				} else {
					// 单个JSON密钥
					newKeys = []string{channel.Key}
				}
			} else {
				// 普通渠道的处理
				inputKeys := strings.SplitSeq(channel.Key, "\n")
				for key := range inputKeys {
					key = strings.TrimSpace(key)
					if key != "" {
						newKeys = append(newKeys, key)
					}
				}
			}

			seen := make(map[string]struct{}, len(existingKeys)+len(newKeys))
			for _, key := range existingKeys {
				normalized := strings.TrimSpace(key)
				if normalized == "" {
					continue
				}
				seen[normalized] = struct{}{}
			}
			dedupedNewKeys := make([]string, 0, len(newKeys))
			for _, key := range newKeys {
				normalized := strings.TrimSpace(key)
				if normalized == "" {
					continue
				}
				if _, ok := seen[normalized]; ok {
					continue
				}
				seen[normalized] = struct{}{}
				dedupedNewKeys = append(dedupedNewKeys, normalized)
			}

			allKeys := append(existingKeys, dedupedNewKeys...)
			return strings.Join(allKeys, "\n"), nil
		}
	}
	requestedKey, err := nextKey(originChannel.Key)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	// An edit that leaves the key as it read it writes no key, so it cannot put
	// back a credential a refresh replaced meanwhile.
	keyChanged := requestedKey != "" && requestedKey != originChannel.Key
	// A type or setting left out keeps the stored one.
	keptKey, keptType, keptPluginKey := originChannel.Key, channel.Type, channel.GetSetting().TaskPluginKey
	if keyChanged {
		keptKey = requestedKey
	}
	if keptType == 0 {
		keptType = originChannel.Type
	}
	if !settingProvided {
		keptPluginKey = originChannel.GetSetting().TaskPluginKey
	}
	if err := service.CheckSubmittedPluginCredentials(keptType, keptPluginKey, keptKey, originChannel.Key); err != nil {
		common.ApiError(c, err)
		return
	}
	// validateChannel checks the plugin config of a request that names type
	// 61; settings sent without the type are checked against the kept plugin.
	if channel.Type == 0 && keptType == constant.ChannelTypeTaskPlugin && channel.OtherSettings != "" {
		if plugin, ok := jsplugin.DefaultRegistry.Get(strings.TrimSpace(keptPluginKey)); ok {
			if err := normalizePluginConfig(&channel.Channel, plugin); err != nil {
				common.ApiError(c, err)
				return
			}
		}
	}
	if keyChanged && keptType == constant.ChannelTypeTaskPlugin {
		checked := channel.Channel
		checked.Type = keptType
		checked.SetSetting(dto.ChannelSettings{TaskPluginKey: keptPluginKey})
		if checked.OtherSettings == "" {
			checked.OtherSettings = originChannel.OtherSettings
		}
		if checked.BaseURL == nil {
			checked.BaseURL = originChannel.BaseURL
		}
		if err := checkPluginChannelKeys(c, &checked, keptKey, originChannel.Key); err != nil {
			common.ApiError(c, err)
			return
		}
	}
	dailyLimitEdit := buildChannelDailyLimitEdit(&channel, requestData)
	var keyBefore, keyAfter string
	err = channel.UpdateConfigurationLocked(dailyLimitEdit, model.RequestAuditChanges(c), func(stored *model.Channel) error {
		channel.ChannelInfo = stored.ChannelInfo
		if channel.MultiKeyMode != nil && *channel.MultiKeyMode != "" {
			channel.ChannelInfo.MultiKeyMode = constant.MultiKeyMode(*channel.MultiKeyMode)
		}
		next := stored.Key
		if keyChanged {
			if stored.Type != originChannel.Type || stored.GetSetting().TaskPluginKey != originChannel.GetSetting().TaskPluginKey || stored.ChannelInfo.IsMultiKey != originChannel.ChannelInfo.IsMultiKey {
				return model.ErrChannelKeyChanged
			}
			var err error
			next, err = nextKey(stored.Key)
			if err != nil {
				return err
			}
		}
		currentType, currentPlugin := keptType, keptPluginKey
		if channel.Type == 0 {
			currentType = stored.Type
		}
		if !settingProvided {
			currentPlugin = stored.GetSetting().TaskPluginKey
		}
		if err := service.CheckSubmittedPluginCredentials(currentType, currentPlugin, next, stored.Key); err != nil {
			return err
		}
		if keyChanged {
			keyBefore, keyAfter = stored.Key, next
			channel.Key = next
		} else {
			channel.Key = ""
		}
		originChannel = stored
		return nil
	}, c.GetInt("admin_token_creator_id"))
	if err != nil {
		if errors.Is(err, model.ErrChannelCostRevisionConflict) || errors.Is(err, model.ErrChannelCostRatioInvalid) {
			channelCostMonitorApiError(c, err)
			return
		}
		common.ApiError(c, err)
		return
	}
	if channel.CostRatio != nil {
		recordChannelCostMonitorLock(c, channel.Id)
	}
	if keyChanged {
		service.RevokeRemovedChannelCredentials(originChannel, keyBefore, keyAfter)
	}
	changedFields := ChannelSecurityChanges(originChannel, &channel.Channel)
	updateAudit := map[string]any{"id": channel.Id, "name": channel.Name, "changed_fields": changedFields, "followup_failed": true}
	if baseURLFromPluginDefault {
		updateAudit["base_url_source"] = "plugin_default"
	}
	defer recordManageAudit(c, "channel.update", updateAudit)
	if dailyLimitEdit.QuotaLimit != nil && *dailyLimitEdit.QuotaLimit != originChannel.DailyQuotaLimit || dailyLimitEdit.AutoRecover != nil && (*dailyLimitEdit.AutoRecover == 1) != originChannel.GetDailyLimitAutoRecover() || dailyLimitEdit.RecoverMinutes != nil && *dailyLimitEdit.RecoverMinutes != originChannel.DailyLimitRecoverMinutes {
		if !slices.Contains(changedFields, "daily_limit") {
			changedFields = append(changedFields, "daily_limit")
		}
		updateAudit["changed_fields"] = changedFields
	}
	model.InitChannelCache()
	service.RefreshChannelDailyLimitConfigs()
	if proxyChanged {
		service.InvalidateProxyClient(originProxy)
	}
	updateAudit["followup_failed"] = false
	channel.Key = ""
	clearChannelInfo(&channel.Channel)
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    channel,
	})
	return
}

func UpdateChannelStatus(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	req := ChannelStatusRequest{}
	if err := c.ShouldBindJSON(&req); err != nil || !isManageableChannelStatus(req.Status) {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	audit := model.RequestAuditChanges(c)
	before := audit.ObserveChannels(model.DB.Model(&model.Channel{}).Where("id = ?", id))
	changed := model.UpdateChannelStatus(id, "", req.Status, "manual operation")
	if changed {
		audit.ChannelWrites(before, model.AuditFields{"status": req.Status})
		model.InitChannelCache()
		if req.Status != common.ChannelStatusEnabled {
			closeActiveChannelWebSockets([]int{id})
		}
	}
	recordManageAudit(c, "channel.status_update", map[string]any{
		"id":      id,
		"status":  req.Status,
		"changed": changed,
	})
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    changed,
	})
}

func BatchUpdateChannelStatus(c *gin.Context) {
	req := ChannelStatusBatchRequest{}
	if err := c.ShouldBindJSON(&req); err != nil || len(req.Ids) == 0 || !isManageableChannelStatus(req.Status) {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	changedCount := 0
	audit := model.RequestAuditChanges(c)
	before := audit.ObserveChannels(model.DB.Model(&model.Channel{}).Where("id IN ?", req.Ids))
	var disabledIDs []int
	for _, id := range req.Ids {
		if model.UpdateChannelStatus(id, "", req.Status, "manual batch operation") {
			for _, row := range before {
				if row.Id == id {
					audit.ChannelWrites([]model.Channel{row}, model.AuditFields{"status": req.Status})
					break
				}
			}
			changedCount++
			if req.Status != common.ChannelStatusEnabled {
				disabledIDs = append(disabledIDs, id)
			}
		}
	}
	if changedCount > 0 {
		model.InitChannelCache()
	}
	if len(disabledIDs) > 0 {
		closeActiveChannelWebSockets(disabledIDs)
	}
	recordManageAudit(c, "channel.status_update_batch", map[string]any{
		"count":  changedCount,
		"total":  len(req.Ids),
		"status": req.Status,
	})
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    changedCount,
	})
}

func isManageableChannelStatus(status int) bool {
	return status == common.ChannelStatusEnabled || status == common.ChannelStatusManuallyDisabled
}

// equalStringPtr 比较两个 *string 是否相等（均为 nil 视为相等）。
func equalStringPtr(a, b *string) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

type fetchModelsRequest struct {
	ChannelID      int     `json:"channel_id"`
	BaseURL        *string `json:"base_url"`
	Type           int     `json:"type"`
	Key            string  `json:"key"`
	TaskPluginKey  string  `json:"task_plugin_key"`
	AdvancedCustom *string `json:"advanced_custom"`
	HeaderOverride *string `json:"header_override"`
	Proxy          *string `json:"proxy"`
}

func buildAdvancedCustomModelPreviewChannel(req fetchModelsRequest) (*model.Channel, error) {
	var channel *model.Channel
	if req.ChannelID > 0 {
		savedChannel, err := model.GetChannelById(req.ChannelID, true)
		if err != nil {
			return nil, err
		}
		if savedChannel.Type != constant.ChannelTypeAdvancedCustom {
			return nil, fmt.Errorf("channel %d is not an advanced custom channel", req.ChannelID)
		}
		channel = savedChannel
	} else {
		key := strings.TrimSpace(req.Key)
		if key != "" {
			key = strings.Split(key, "\n")[0]
		}
		channel = &model.Channel{
			Type: req.Type,
			Key:  key,
		}
	}

	if channel.Type != constant.ChannelTypeAdvancedCustom {
		return nil, fmt.Errorf("channel type must be advanced custom")
	}
	if req.BaseURL != nil {
		baseURL := strings.TrimSpace(*req.BaseURL)
		channel.BaseURL = &baseURL
	}

	settings := channel.GetOtherSettings()
	if req.AdvancedCustom != nil {
		rawConfig := strings.TrimSpace(*req.AdvancedCustom)
		if rawConfig == "" {
			return nil, fmt.Errorf("advanced_custom is required")
		}
		var config dto.AdvancedCustomConfig
		if err := common.UnmarshalJsonStr(rawConfig, &config); err != nil {
			return nil, err
		}
		settings.AdvancedCustom = &config
	} else if req.ChannelID <= 0 {
		return nil, fmt.Errorf("advanced_custom is required")
	}
	channel.SetOtherSettings(settings)

	if req.HeaderOverride != nil {
		rawHeaderOverride := strings.TrimSpace(*req.HeaderOverride)
		if rawHeaderOverride != "" {
			var headerOverride map[string]any
			if err := common.UnmarshalJsonStr(rawHeaderOverride, &headerOverride); err != nil {
				return nil, fmt.Errorf("header_override must be a JSON object: %w", err)
			}
		}
		channel.HeaderOverride = &rawHeaderOverride
	}
	if req.Proxy != nil {
		channelSettings := channel.GetSetting()
		channelSettings.Proxy = strings.TrimSpace(*req.Proxy)
		channel.SetSetting(channelSettings)
	}

	if err := validateChannel(channel, false); err != nil {
		return nil, err
	}
	return channel, nil
}

// checkPluginChannelKeys runs the checkKey of a task plugin channel's plugin
// on the key lines an administrator typed in: those of key that storedKey
// does not hold.
func checkPluginChannelKeys(c *gin.Context, channel *model.Channel, key, storedKey string) error {
	if channel == nil || channel.Type != constant.ChannelTypeTaskPlugin {
		return nil
	}
	plugin, ok := jsplugin.DefaultRegistry.Get(channel.GetSetting().TaskPluginKey)
	if !ok {
		return nil
	}
	config := plugin.ChannelConfigFor(channel.GetOtherSettings().PluginConfig)
	return service.CheckPluginKeys(c.Request.Context(), plugin, channel.GetBaseURL(), config, key, storedKey, i18n.StatedLang(c))
}

// applyTaskPluginModelPreview sets up an unsaved task plugin channel for a
// model list preview as the Advanced Custom preview does: the plugin's
// meta.baseUrl stands in for an empty base URL, and the form's header
// override and proxy apply.
func applyTaskPluginModelPreview(channel *model.Channel, req fetchModelsRequest) error {
	pluginKey := strings.TrimSpace(req.TaskPluginKey)
	settings := dto.ChannelSettings{TaskPluginKey: pluginKey}
	if req.Proxy != nil {
		settings.Proxy = strings.TrimSpace(*req.Proxy)
	}
	channel.SetSetting(settings)
	if channel.GetBaseURL() == "" {
		if plugin, ok := jsplugin.DefaultRegistry.Get(pluginKey); ok && plugin.Meta.BaseURL != "" {
			baseURL := plugin.Meta.BaseURL
			channel.BaseURL = &baseURL
		}
	}
	if req.HeaderOverride != nil {
		rawHeaderOverride := strings.TrimSpace(*req.HeaderOverride)
		if rawHeaderOverride != "" {
			var headerOverride map[string]any
			if err := common.UnmarshalJsonStr(rawHeaderOverride, &headerOverride); err != nil {
				return fmt.Errorf("header_override must be a JSON object: %w", err)
			}
		}
		channel.HeaderOverride = &rawHeaderOverride
	}
	return nil
}

func FetchModels(c *gin.Context) {
	var req fetchModelsRequest

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "Invalid request",
		})
		return
	}

	var channel *model.Channel
	if req.Type == constant.ChannelTypeAdvancedCustom || req.ChannelID > 0 {
		var err error
		channel, err = buildAdvancedCustomModelPreviewChannel(req)
		if err != nil {
			common.ApiError(c, err)
			return
		}
	} else {
		baseURL := ""
		if req.BaseURL != nil {
			baseURL = strings.TrimSpace(*req.BaseURL)
		}
		if baseURL == "" {
			baseURL = constant.GetChannelBaseURL(req.Type)
		}

		key := strings.TrimSpace(req.Key)
		if req.Type != constant.ChannelTypeCodex {
			key = strings.Split(key, "\n")[0]
		}
		channel = &model.Channel{
			Type:    req.Type,
			Key:     key,
			BaseURL: &baseURL,
		}
		if req.Type == constant.ChannelTypeTaskPlugin {
			if err := applyTaskPluginModelPreview(channel, req); err != nil {
				common.ApiError(c, err)
				return
			}
		}
	}

	models, err := fetchChannelUpstreamModelIDs(channel)
	if err != nil {
		common.ApiErrorT(c, "Failed to fetch models: {{error}}", map[string]any{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    models,
	})
}

func BatchSetChannelTag(c *gin.Context) {
	channelBatch := ChannelBatch{}
	err := c.ShouldBindJSON(&channelBatch)
	if err != nil || len(channelBatch.Ids) == 0 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	audit := model.RequestAuditChanges(c)
	before := audit.ObserveChannels(model.DB.Model(&model.Channel{}).Where("id IN ?", channelBatch.Ids))
	err = model.BatchSetChannelTag(channelBatch.Ids, channelBatch.Tag)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	model.InitChannelCache()
	audit.ChannelWrites(before, model.AuditFields{"tag": channelBatch.Tag})
	recordManageAudit(c, "channel.tag_batch_set", map[string]any{
		"count": len(channelBatch.Ids),
	})
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    len(channelBatch.Ids),
	})
	return
}

func GetTagModels(c *gin.Context) {
	tag := c.Query("tag")
	if tag == "" {
		common.ApiErrorStatus(c, http.StatusBadRequest, common.NewMessage("Tag cannot be empty"))
		return
	}

	channels, err := model.GetChannelsByTag(tag, false, false) // idSort=false, selectAll=false
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"message": err.Error(),
		})
		return
	}

	var longestModels string
	maxLength := 0

	// Find the longest models string among all channels with the given tag
	for _, channel := range channels {
		if channel.Models != "" {
			currentModels := strings.Split(channel.Models, ",")
			if len(currentModels) > maxLength {
				maxLength = len(currentModels)
				longestModels = channel.Models
			}
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    longestModels,
	})
	return
}

// CopyChannel handles cloning an existing channel with its key.
// POST /api/channel/copy/:id
// Optional query params:
//
//	suffix         - string appended to the original name (default "_copy")
//	reset_balance  - bool, when true will reset balance & used_quota to 0 (default true)
func CopyChannel(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"success": false, "message": "invalid id"})
		return
	}

	suffix := c.DefaultQuery("suffix", "_copy")
	resetBalance := true
	if rbStr := c.DefaultQuery("reset_balance", "true"); rbStr != "" {
		if v, err := strconv.ParseBool(rbStr); err == nil {
			resetBalance = v
		}
	}

	// fetch original channel with key
	origin, err := model.GetChannelById(id, true)
	if err != nil {
		common.SysError(common.LogText("failed to get channel by id: %s", err.Error()))
		common.ApiErrorT(c, "Failed to fetch channel. Please try again later")
		return
	}
	if (origin.Type == constant.ChannelTypeTaskPlugin || len(origin.GetSetting().TaskPluginBindings()) > 0) &&
		!middleware.RequirePATPermission(c, authz.TaskPluginBind) {
		c.JSON(http.StatusOK, gin.H{"success": false, "message": "task plugin channels require the task_plugin.bind permission"})
		return
	}

	// clone channel
	clone := *origin // shallow copy is sufficient as we will overwrite primitives
	clone.Id = 0     // let DB auto-generate
	clone.CreatedTime = common.GetTimestamp()
	clone.Name = origin.Name + suffix
	clone.TestTime = 0
	clone.ResponseTime = 0
	if resetBalance {
		clone.Balance = 0
		clone.UsedQuota = 0
	}
	// 每日上限的禁用标记是服务端管理的运行时状态，不能随浅拷贝带到副本上：
	// 否则副本会被当成「今日因限额被禁用」，在筛选和状态列里显示错误原因，
	// 并且到了次日会被恢复任务「恢复」成启用——而它从未被本功能禁用过。
	if origin.CostMonitorDisabledAt > 0 {
		clone.Status = common.ChannelStatusManuallyDisabled
		info := clone.GetOtherInfo()
		info["status_reason"] = ""
		info["status_time"] = common.GetTimestamp()
		clone.SetOtherInfo(info)
	}
	clone.CostMonitorDisabledAt = 0
	clone.CostMonitor = nil
	clone.CostRevision = nil
	clone.DailyLimitDisabledAt = 0
	clone.DailyLimitDisabledDate = 0
	clone.DailyUsage = nil
	// 副本从复制时刻开启自己的第一轮，不继承原渠道的轮次。
	clone.NormalizeDailyLimitRecovery(common.GetTimestamp())
	service.DropPluginCredentials(&clone)

	if err := clone.ValidateSettings(); err != nil {
		common.SysError(common.LogText("failed to validate cloned channel: %s", err.Error()))
		c.JSON(http.StatusOK, gin.H{"success": false, "message": "Failed to copy channel: invalid channel settings"})
		return
	}

	// insert
	if err := clone.Insert(c.GetInt("id")); err != nil {
		common.SysError(common.LogText("failed to clone channel: %s", err.Error()))
		common.ApiErrorT(c, "Failed to copy channel. Please try again later")
		return
	}
	model.InitChannelCache()
	model.RequestAuditChanges(c).Add(model.AuditTarget("channel", clone.Id, clone.Name), nil, model.ChannelAuditSnapshot(&clone))
	recordManageAudit(c, "channel.copy", map[string]any{
		"sourceId": id,
		"id":       clone.Id,
		"name":     clone.Name,
	})
	// success
	c.JSON(http.StatusOK, gin.H{"success": true, "message": "", "data": gin.H{"id": clone.Id}})
}

// MultiKeyManageRequest represents the request for multi-key management operations
type MultiKeyManageRequest struct {
	ChannelId int    `json:"channel_id"`
	Action    string `json:"action"`              // "disable_key", "enable_key", "delete_key", "delete_disabled_keys", "get_key_status"
	KeyIndex  *int   `json:"key_index,omitempty"` // for disable_key, enable_key, and delete_key actions
	Page      int    `json:"page,omitempty"`      // for get_key_status pagination
	PageSize  int    `json:"page_size,omitempty"` // for get_key_status pagination
	Status    *int   `json:"status,omitempty"`    // for get_key_status filtering: 1=enabled, 2=manual_disabled, 3=auto_disabled, nil=all
}

// MultiKeyStatusResponse represents the response for key status query
type MultiKeyStatusResponse struct {
	Keys       []KeyStatus `json:"keys"`
	Total      int         `json:"total"`
	Page       int         `json:"page"`
	PageSize   int         `json:"page_size"`
	TotalPages int         `json:"total_pages"`
	// Statistics
	EnabledCount        int `json:"enabled_count"`
	ManualDisabledCount int `json:"manual_disabled_count"`
	AutoDisabledCount   int `json:"auto_disabled_count"`
}

type KeyStatus struct {
	Index        int    `json:"index"`
	Status       int    `json:"status"` // 1: enabled, 2: disabled
	DisabledTime int64  `json:"disabled_time,omitempty"`
	Reason       string `json:"reason,omitempty"`
	KeyPreview   string `json:"key_preview"` // first 10 chars of key for identification
}

// ManageMultiKeys handles multi-key management operations
func ManageMultiKeys(c *gin.Context) {
	request := MultiKeyManageRequest{}
	err := c.ShouldBindJSON(&request)
	if err != nil {
		common.ApiError(c, err)
		return
	}

	// Key status shares channel_info with the polling cursor and
	// UpdateChannelStatus; read and write it under the same lock.
	lock := model.GetChannelPollingLock(request.ChannelId)
	lock.Lock()
	defer lock.Unlock()

	channel, err := model.GetChannelById(request.ChannelId, true)
	if err != nil {
		common.ApiErrorT(c, "Channel does not exist")
		return
	}

	if !channel.ChannelInfo.IsMultiKey {
		common.ApiErrorT(c, "This channel is not in multi-key mode")
		return
	}
	if multiKeyActionRequiresSensitiveWrite(request.Action) &&
		!middleware.RequirePATPermission(c, authz.ChannelSensitiveWrite) {
		common.ApiErrorT(c, "Unauthorized, insufficient privileges")
		return
	}

	auditCommitted := false
	auditBefore := model.ChannelAuditSnapshot(channel)
	if request.Action == "get_key_status" {
		markAuditLogged(c)
	} else {
		// Registered before Unlock: audit executes only after the shared lock is released.
		defer func() {
			if auditCommitted {
				model.RequestAuditChanges(c).Add(model.AuditTarget("channel", channel.Id, channel.Name), auditBefore, model.ChannelAuditSnapshot(channel))
			}
			recordManageAudit(c, "channel.multi_key_manage", map[string]any{"id": channel.Id, "action": request.Action, "success": auditCommitted})
		}()
	}

	switch request.Action {
	case "get_key_status":
		keys := channel.GetKeys()

		// Default pagination parameters
		page := request.Page
		pageSize := request.PageSize
		if page <= 0 {
			page = 1
		}
		if pageSize <= 0 {
			pageSize = 50 // Default page size
		}

		// Statistics for all keys (unchanged by filtering)
		var enabledCount, manualDisabledCount, autoDisabledCount int

		// Build all key status data first
		var allKeyStatusList []KeyStatus
		for i, key := range keys {
			status := 1 // default enabled
			var disabledTime int64
			var reason string

			if channel.ChannelInfo.MultiKeyStatusList != nil {
				if s, exists := channel.ChannelInfo.MultiKeyStatusList[i]; exists {
					status = s
				}
			}

			// Count for statistics (all keys)
			switch status {
			case 1:
				enabledCount++
			case 2:
				manualDisabledCount++
			case 3:
				autoDisabledCount++
			}

			if status != 1 {
				if channel.ChannelInfo.MultiKeyDisabledTime != nil {
					disabledTime = channel.ChannelInfo.MultiKeyDisabledTime[i]
				}
				if channel.ChannelInfo.MultiKeyDisabledReason != nil {
					reason = channel.ChannelInfo.MultiKeyDisabledReason[i]
				}
			}

			// Create key preview (first 10 chars); a plugin credential shows its label.
			keyPreview := key
			if preview, ok := service.PluginCredentialPreview(key); ok {
				keyPreview = preview
			} else if len(key) > 10 {
				keyPreview = key[:10] + "..."
			}
			if c.GetBool("use_access_token") {
				keyPreview = ""
				reason = ""
			}

			allKeyStatusList = append(allKeyStatusList, KeyStatus{
				Index:        i,
				Status:       status,
				DisabledTime: disabledTime,
				Reason:       common.PublicErrorText(reason),
				KeyPreview:   keyPreview,
			})
		}

		// Apply status filter if specified
		var filteredKeyStatusList []KeyStatus
		if request.Status != nil {
			for _, keyStatus := range allKeyStatusList {
				if keyStatus.Status == *request.Status {
					filteredKeyStatusList = append(filteredKeyStatusList, keyStatus)
				}
			}
		} else {
			filteredKeyStatusList = allKeyStatusList
		}

		// Calculate pagination based on filtered results
		filteredTotal := len(filteredKeyStatusList)
		totalPages := (filteredTotal + pageSize - 1) / pageSize
		if totalPages == 0 {
			totalPages = 1
		}
		if page > totalPages {
			page = totalPages
		}

		// Calculate range for current page
		start := (page - 1) * pageSize
		end := min(start+pageSize, filteredTotal)

		// Get the page data
		var pageKeyStatusList []KeyStatus
		if start < filteredTotal {
			pageKeyStatusList = filteredKeyStatusList[start:end]
		}

		c.JSON(http.StatusOK, gin.H{
			"success": true,
			"message": "",
			"data": MultiKeyStatusResponse{
				Keys:                pageKeyStatusList,
				Total:               filteredTotal, // Total of filtered results
				Page:                page,
				PageSize:            pageSize,
				TotalPages:          totalPages,
				EnabledCount:        enabledCount,        // Overall statistics
				ManualDisabledCount: manualDisabledCount, // Overall statistics
				AutoDisabledCount:   autoDisabledCount,   // Overall statistics
			},
		})
		return

	case "disable_key":
		if request.KeyIndex == nil {
			common.ApiErrorT(c, "No key index specified to disable")
			return
		}

		keyIndex := *request.KeyIndex
		if keyIndex < 0 || keyIndex >= channel.ChannelInfo.MultiKeySize {
			common.ApiErrorT(c, "Key index out of range")
			return
		}

		shouldCloseWebSocket := false
		err = saveManagedKeyStatus(channel.Id, func(stored *model.Channel) error {
			if stored.ChannelInfo.MultiKeyStatusList == nil {
				stored.ChannelInfo.MultiKeyStatusList = make(map[int]int)
			}
			if stored.ChannelInfo.MultiKeyDisabledTime == nil {
				stored.ChannelInfo.MultiKeyDisabledTime = make(map[int]int64)
			}
			if stored.ChannelInfo.MultiKeyDisabledReason == nil {
				stored.ChannelInfo.MultiKeyDisabledReason = make(map[int]string)
			}

			stored.ChannelInfo.MultiKeyStatusList[keyIndex] = 2 // disabled

			shouldCloseWebSocket = disableMultiKeyChannelIfUnavailable(stored)
			return nil
		})
		if err != nil {
			common.ApiError(c, err)
			return
		}
		auditCommitted = true
		model.InitChannelCache()
		if shouldCloseWebSocket {
			closeActiveChannelWebSockets([]int{channel.Id})
		}
		common.ApiSuccessT(c, "Key disabled", nil)
		return

	case "enable_key":
		if request.KeyIndex == nil {
			common.ApiErrorT(c, "No key index specified to enable")
			return
		}

		keyIndex := *request.KeyIndex
		if keyIndex < 0 || keyIndex >= channel.ChannelInfo.MultiKeySize {
			common.ApiErrorT(c, "Key index out of range")
			return
		}

		err = saveManagedKeyStatus(channel.Id, func(stored *model.Channel) error {
			// 从状态列表中删除该密钥的记录，使其回到默认启用状态
			delete(stored.ChannelInfo.MultiKeyStatusList, keyIndex)
			delete(stored.ChannelInfo.MultiKeyDisabledTime, keyIndex)
			delete(stored.ChannelInfo.MultiKeyDisabledReason, keyIndex)
			restoreMultiKeyChannelIfAvailable(stored)
			return nil
		})
		if err != nil {
			common.ApiError(c, err)
			return
		}

		auditCommitted = true
		model.InitChannelCache()
		common.ApiSuccessT(c, "Key enabled", nil)
		return

	case "enable_all_keys":
		// 清空所有禁用状态，使所有密钥回到默认启用状态
		var enabledCount int
		err = saveManagedKeyStatus(channel.Id, func(stored *model.Channel) error {
			enabledCount = len(stored.ChannelInfo.MultiKeyStatusList)
			stored.ChannelInfo.MultiKeyStatusList = make(map[int]int)
			stored.ChannelInfo.MultiKeyDisabledTime = make(map[int]int64)
			stored.ChannelInfo.MultiKeyDisabledReason = make(map[int]string)
			restoreMultiKeyChannelIfAvailable(stored)
			return nil
		})
		if err != nil {
			common.ApiError(c, err)
			return
		}

		auditCommitted = true
		model.InitChannelCache()
		common.ApiSuccessT(c, "Enabled {{count}} keys", nil, map[string]any{"count": enabledCount})
		return

	case "disable_all_keys":
		// 禁用所有启用的密钥
		var disabledCount int
		shouldCloseWebSocket := false
		err = saveManagedKeyStatus(channel.Id, func(stored *model.Channel) error {
			if stored.ChannelInfo.MultiKeyStatusList == nil {
				stored.ChannelInfo.MultiKeyStatusList = make(map[int]int)
			}
			if stored.ChannelInfo.MultiKeyDisabledTime == nil {
				stored.ChannelInfo.MultiKeyDisabledTime = make(map[int]int64)
			}
			if stored.ChannelInfo.MultiKeyDisabledReason == nil {
				stored.ChannelInfo.MultiKeyDisabledReason = make(map[int]string)
			}

			disabledCount = 0
			for i := range stored.ChannelInfo.MultiKeySize {
				status := 1 // default enabled
				if s, exists := stored.ChannelInfo.MultiKeyStatusList[i]; exists {
					status = s
				}

				// 只禁用当前启用的密钥
				if status == 1 {
					stored.ChannelInfo.MultiKeyStatusList[i] = 2 // disabled
					disabledCount++
				}
			}

			if disabledCount == 0 {
				return common.NewMessage("No keys to disable")
			}
			shouldCloseWebSocket = disableMultiKeyChannelIfUnavailable(stored)
			return nil
		})
		if err != nil {
			common.ApiError(c, err)
			return
		}
		auditCommitted = true
		model.InitChannelCache()
		if shouldCloseWebSocket {
			closeActiveChannelWebSockets([]int{channel.Id})
		}
		common.ApiSuccessT(c, "Disabled {{count}} keys", nil, map[string]any{"count": disabledCount})
		return

	case "delete_key":
		if request.KeyIndex == nil {
			common.ApiErrorT(c, "No key index specified to delete")
			return
		}

		keyIndex := *request.KeyIndex
		// The keys change under the channel's key lock, from the stored ones: a
		// refresh may have replaced a credential since channel was read.
		var keyBefore string
		shouldCloseWebSocket := false
		stored, err := model.UpdateChannelLocked(channel.Id, func(stored *model.Channel) error {
			if keyIndex < 0 || keyIndex >= stored.ChannelInfo.MultiKeySize {
				return common.NewMessage("Key index out of range")
			}

			keyBefore = stored.Key
			keys := stored.GetKeys()
			var remainingKeys []string
			var newStatusList = make(map[int]int)
			var newDisabledTime = make(map[int]int64)
			var newDisabledReason = make(map[int]string)

			newIndex := 0
			for i, key := range keys {
				// 跳过要删除的密钥
				if i == keyIndex {
					continue
				}

				remainingKeys = append(remainingKeys, key)

				// 保留其他密钥的状态信息，重新索引
				if stored.ChannelInfo.MultiKeyStatusList != nil {
					if status, exists := stored.ChannelInfo.MultiKeyStatusList[i]; exists && status != 1 {
						newStatusList[newIndex] = status
					}
				}
				if stored.ChannelInfo.MultiKeyDisabledTime != nil {
					if t, exists := stored.ChannelInfo.MultiKeyDisabledTime[i]; exists {
						newDisabledTime[newIndex] = t
					}
				}
				if stored.ChannelInfo.MultiKeyDisabledReason != nil {
					if r, exists := stored.ChannelInfo.MultiKeyDisabledReason[i]; exists {
						newDisabledReason[newIndex] = r
					}
				}
				newIndex++
			}

			if len(remainingKeys) == 0 {
				return common.NewMessage("Cannot delete the last key")
			}

			// Update channel with remaining keys
			stored.Key = strings.Join(remainingKeys, "\n")
			stored.ChannelInfo.MultiKeySize = len(remainingKeys)
			stored.ChannelInfo.MultiKeyStatusList = newStatusList
			stored.ChannelInfo.MultiKeyDisabledTime = newDisabledTime
			stored.ChannelInfo.MultiKeyDisabledReason = newDisabledReason

			shouldCloseWebSocket = disableMultiKeyChannelIfUnavailable(stored)
			return nil
		})
		if err != nil {
			common.ApiError(c, err)
			return
		}
		auditCommitted = true
		model.InitChannelCache()
		service.RevokeRemovedChannelCredentials(stored, keyBefore, stored.Key)
		if shouldCloseWebSocket {
			closeActiveChannelWebSockets([]int{channel.Id})
		}
		common.ApiSuccessT(c, "Key deleted", nil)
		return

	case "delete_disabled_keys":
		// As delete_key, from the stored keys under the channel's key lock.
		var keyBefore string
		var deletedCount int
		shouldCloseWebSocket := false
		stored, err := model.UpdateChannelLocked(channel.Id, func(stored *model.Channel) error {
			keyBefore = stored.Key
			keys := stored.GetKeys()
			var remainingKeys []string
			var newStatusList = make(map[int]int)
			var newDisabledTime = make(map[int]int64)
			var newDisabledReason = make(map[int]string)

			newIndex := 0
			for i, key := range keys {
				status := 1 // default enabled
				if stored.ChannelInfo.MultiKeyStatusList != nil {
					if s, exists := stored.ChannelInfo.MultiKeyStatusList[i]; exists {
						status = s
					}
				}

				// 只删除自动禁用（status == 3）的密钥，保留启用（status == 1）和手动禁用（status == 2）的密钥
				if status == 3 {
					deletedCount++
				} else {
					remainingKeys = append(remainingKeys, key)
					// 保留非自动禁用密钥的状态信息，重新索引
					if status != 1 {
						newStatusList[newIndex] = status
						if stored.ChannelInfo.MultiKeyDisabledTime != nil {
							if t, exists := stored.ChannelInfo.MultiKeyDisabledTime[i]; exists {
								newDisabledTime[newIndex] = t
							}
						}
						if stored.ChannelInfo.MultiKeyDisabledReason != nil {
							if r, exists := stored.ChannelInfo.MultiKeyDisabledReason[i]; exists {
								newDisabledReason[newIndex] = r
							}
						}
					}
					newIndex++
				}
			}

			if deletedCount == 0 {
				return common.NewMessage("No auto-disabled keys to delete")
			}

			// Update channel with remaining keys
			stored.Key = strings.Join(remainingKeys, "\n")
			stored.ChannelInfo.MultiKeySize = len(remainingKeys)
			stored.ChannelInfo.MultiKeyStatusList = newStatusList
			stored.ChannelInfo.MultiKeyDisabledTime = newDisabledTime
			stored.ChannelInfo.MultiKeyDisabledReason = newDisabledReason

			shouldCloseWebSocket = disableMultiKeyChannelIfUnavailable(stored)
			return nil
		})
		if err != nil {
			common.ApiError(c, err)
			return
		}
		auditCommitted = true
		model.InitChannelCache()
		service.RevokeRemovedChannelCredentials(stored, keyBefore, stored.Key)
		if shouldCloseWebSocket {
			closeActiveChannelWebSockets([]int{channel.Id})
		}
		common.ApiSuccessT(c, "Deleted {{count}} auto-disabled keys", deletedCount, map[string]any{"count": deletedCount})
		return

	default:
		common.ApiErrorT(c, "Unsupported operation")
		return
	}
}

func multiKeyActionRequiresSensitiveWrite(action string) bool {
	return action == "delete_key" || action == "delete_disabled_keys"
}

// OllamaPullModel 拉取 Ollama 模型
func OllamaPullModel(c *gin.Context) {
	var req struct {
		ChannelID int    `json:"channel_id"`
		ModelName string `json:"model_name"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "Invalid request parameters",
		})
		return
	}

	if req.ChannelID == 0 || req.ModelName == "" {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "Channel ID and model name are required",
		})
		return
	}

	// 获取渠道信息
	channel, err := model.GetChannelById(req.ChannelID, true)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{
			"success": false,
			"message": "Channel not found",
		})
		return
	}

	// 检查是否是 Ollama 渠道
	if channel.Type != constant.ChannelTypeOllama {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "This operation is only supported for Ollama channels",
		})
		return
	}

	baseURL := constant.GetChannelBaseURL(channel.Type)
	if channel.GetBaseURL() != "" {
		baseURL = channel.GetBaseURL()
	}

	key := strings.Split(channel.Key, "\n")[0]
	err = ollama.PullOllamaModel(baseURL, key, req.ModelName)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"message": fmt.Sprintf("Failed to pull model: %s", common.PublicError(err)),
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": fmt.Sprintf("Model %s pulled successfully", req.ModelName),
	})
}

// OllamaPullModelStream 流式拉取 Ollama 模型
func OllamaPullModelStream(c *gin.Context) {
	var req struct {
		ChannelID int    `json:"channel_id"`
		ModelName string `json:"model_name"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "Invalid request parameters",
		})
		return
	}

	if req.ChannelID == 0 || req.ModelName == "" {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "Channel ID and model name are required",
		})
		return
	}

	// 获取渠道信息
	channel, err := model.GetChannelById(req.ChannelID, true)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{
			"success": false,
			"message": "Channel not found",
		})
		return
	}

	// 检查是否是 Ollama 渠道
	if channel.Type != constant.ChannelTypeOllama {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "This operation is only supported for Ollama channels",
		})
		return
	}

	baseURL := constant.GetChannelBaseURL(channel.Type)
	if channel.GetBaseURL() != "" {
		baseURL = channel.GetBaseURL()
	}

	// 设置 SSE 头部
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("Access-Control-Allow-Origin", "*")

	key := strings.Split(channel.Key, "\n")[0]

	// 创建进度回调函数
	progressCallback := func(progress ollama.OllamaPullResponse) {
		progress.Status = common.PublicErrorText(progress.Status)
		data, _ := common.Marshal(progress)
		fmt.Fprintf(c.Writer, "data: %s\n\n", string(data))
		c.Writer.Flush()
	}

	// 执行拉取
	err = ollama.PullOllamaModelStream(baseURL, key, req.ModelName, progressCallback)

	if err != nil {
		errorData, _ := common.Marshal(gin.H{
			"error": common.PublicError(err).Error(),
		})
		fmt.Fprintf(c.Writer, "data: %s\n\n", string(errorData))
	} else {
		successData, _ := json.Marshal(gin.H{
			"message": fmt.Sprintf("Model %s pulled successfully", req.ModelName),
		})
		fmt.Fprintf(c.Writer, "data: %s\n\n", string(successData))
	}

	// 发送结束标志
	fmt.Fprintf(c.Writer, "data: [DONE]\n\n")
	c.Writer.Flush()
}

// OllamaDeleteModel 删除 Ollama 模型
func OllamaDeleteModel(c *gin.Context) {
	var req struct {
		ChannelID int    `json:"channel_id"`
		ModelName string `json:"model_name"`
	}

	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "Invalid request parameters",
		})
		return
	}

	if req.ChannelID == 0 || req.ModelName == "" {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "Channel ID and model name are required",
		})
		return
	}

	// 获取渠道信息
	channel, err := model.GetChannelById(req.ChannelID, true)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{
			"success": false,
			"message": "Channel not found",
		})
		return
	}

	// 检查是否是 Ollama 渠道
	if channel.Type != constant.ChannelTypeOllama {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "This operation is only supported for Ollama channels",
		})
		return
	}

	baseURL := constant.GetChannelBaseURL(channel.Type)
	if channel.GetBaseURL() != "" {
		baseURL = channel.GetBaseURL()
	}

	key := strings.Split(channel.Key, "\n")[0]
	err = ollama.DeleteOllamaModel(baseURL, key, req.ModelName)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"success": false,
			"message": fmt.Sprintf("Failed to delete model: %s", common.PublicError(err)),
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": fmt.Sprintf("Model %s deleted successfully", req.ModelName),
	})
}

// OllamaVersion 获取 Ollama 服务版本信息
func OllamaVersion(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "Invalid channel id",
		})
		return
	}

	channel, err := model.GetChannelById(id, true)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{
			"success": false,
			"message": "Channel not found",
		})
		return
	}

	if channel.Type != constant.ChannelTypeOllama {
		c.JSON(http.StatusBadRequest, gin.H{
			"success": false,
			"message": "This operation is only supported for Ollama channels",
		})
		return
	}

	baseURL := constant.GetChannelBaseURL(channel.Type)
	if channel.GetBaseURL() != "" {
		baseURL = channel.GetBaseURL()
	}

	key := strings.Split(channel.Key, "\n")[0]
	version, err := ollama.FetchOllamaVersion(baseURL, key)
	if err != nil {
		common.ApiErrorT(c, "Failed to fetch Ollama version: {{error}}", map[string]any{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data": gin.H{
			"version": version,
		},
	})
}
