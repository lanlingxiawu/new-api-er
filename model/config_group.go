package model

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/performance_setting"
	"github.com/QuantumNous/new-api/setting/price_monitor_setting"
	"gorm.io/gorm"
)

var configGroupMu sync.Mutex

var ErrGroupRetryTimesInvalid = errors.New("invalid group retry counts")

// SaveGroupRetryPolicy commits the complete editor before publishing either setting.
func SaveGroupRetryPolicy(times string, values map[string]string, audit ...*AuditChanges) (bool, error) {
	configGroupMu.Lock()
	defer configGroupMu.Unlock()
	return saveGroupRetryStatusPolicy(&times, values, audit...)
}

func saveGroupRetryStatusPolicy(times *string, values map[string]string, audit ...*AuditChanges) (bool, error) {
	if times != nil {
		if err := operation_setting.CheckGroupRetryTimes(*times); err != nil {
			return false, fmt.Errorf("%w: %v", ErrGroupRetryTimesInvalid, err)
		}
	}
	draft, err := operation_setting.ParseGroupRetryStatusUpdate(values)
	if err != nil {
		return false, err
	}
	prefixed := make(map[string]string, len(values)+1)
	for key, value := range values {
		prefixed["group_retry_status_setting."+key] = value
	}
	if _, ok := values["enabled"]; ok {
		prefixed["group_retry_status_setting.enabled"] = strconv.FormatBool(draft.Enabled)
	}
	if times != nil {
		prefixed["GroupRetryTimes"] = *times
	}
	if err := persistOptionsTx(prefixed, audit...); err != nil {
		return false, err
	}
	if times != nil {
		if err := operation_setting.UpdateGroupRetryTimesByJSONString(*times); err != nil {
			return true, err
		}
	}
	operation_setting.ReplaceGroupRetryStatusSetting(draft)
	common.OptionMapRWMutex.Lock()
	for key, value := range prefixed {
		common.OptionMap[key] = value
	}
	common.OptionMapRWMutex.Unlock()
	return true, nil
}

func SaveConfigGroup(module string, values map[string]string, audit ...*AuditChanges) (bool, error) {
	configGroupMu.Lock()
	defer configGroupMu.Unlock()
	if len(values) == 0 {
		return false, fmt.Errorf("configuration values are required")
	}
	prefixed := make(map[string]string, len(values))
	switch module {
	case "claude_stream_validation_setting", "stream_protocol_validation_setting":
		raw, ok := values["enabled"]
		if !ok || len(values) != 1 {
			return false, fmt.Errorf("configuration field is not editable")
		}
		if raw != "true" && raw != "false" {
			return false, fmt.Errorf("invalid boolean configuration value")
		}
		values = map[string]string{"enabled": raw}
		prefixed[module+".enabled"] = values["enabled"]
		if err := saveStreamValidationOptions(prefixed, audit...); err != nil {
			return false, err
		}
		return true, nil
	case "stream_usage_setting":
		raw, ok := values["enabled"]
		if !ok || len(values) != 1 {
			return false, fmt.Errorf("configuration field is not editable")
		}
		if raw != "true" && raw != "false" {
			return false, fmt.Errorf("invalid boolean configuration value")
		}
		prefixed[module+".enabled"] = raw
		if err := persistOptionsTx(prefixed, audit...); err != nil {
			return false, err
		}
		operation_setting.ReplaceStreamUsageSetting(operation_setting.StreamUsageSetting{
			Enabled: raw == "true",
		})
	case "group_retry_policy", "group_retry_times", "group_retry_guard_setting":
		var err error
		prefixed, err = saveGroupRetryPolicy(module, values, audit...)
		if err != nil {
			return false, err
		}
	case "performance_setting":
		draft, err := performance_setting.ParsePerformanceUpdate(values)
		if err != nil {
			return false, err
		}
		for k, v := range values {
			prefixed[module+"."+k] = v
		}
		if err := persistOptionsTx(prefixed, audit...); err != nil {
			return false, err
		}
		performance_setting.ReplacePerformanceSetting(draft)

	case "group_retry_status_setting":
		return saveGroupRetryStatusPolicy(nil, values, audit...)
	case "probe_routing_setting":
		if len(values) != 1 {
			return false, fmt.Errorf("invalid probe routing configuration")
		}
		raw, ok := values["max_input_chars"]
		if !ok {
			return false, fmt.Errorf("configuration field is not editable")
		}
		limit, err := strconv.Atoi(raw)
		if err != nil {
			return false, fmt.Errorf("invalid integer configuration value")
		}
		draft := operation_setting.ProbeRoutingSetting{MaxInputChars: limit}
		if err := operation_setting.ValidateProbeRoutingSetting(draft); err != nil {
			return false, err
		}
		prefixed[module+".max_input_chars"] = raw
		if err := persistOptionsTx(prefixed, audit...); err != nil {
			return false, err
		}
		operation_setting.ReplaceProbeRoutingSetting(draft)
	case "rate_limit_setting":
		draft := operation_setting.GetRateLimitSetting()
		if err := validateGroupFields(values, rateLimitFields); err != nil {
			return false, err
		}
		if err := config.UpdateConfigFromMap(&draft, values); err != nil {
			return false, err
		}
		if err := operation_setting.ValidateRateLimitSetting(draft); err != nil {
			return false, err
		}
		for k, v := range values {
			prefixed[module+"."+k] = v
		}
		if err := persistOptionsTx(prefixed, audit...); err != nil {
			return false, err
		}
		operation_setting.ReplaceRateLimitSetting(draft)
	case "db_pool_setting":
		draft := operation_setting.GetDBPoolSetting()
		if err := validateGroupFields(values, dbPoolFields); err != nil {
			return false, err
		}
		if err := config.UpdateConfigFromMap(&draft, values); err != nil {
			return false, err
		}
		if err := operation_setting.ValidateDBPoolSetting(draft); err != nil {
			return false, err
		}
		for k, v := range values {
			prefixed[module+"."+k] = v
		}
		if err := persistOptionsTx(prefixed, audit...); err != nil {
			return false, err
		}
		operation_setting.ReplaceDBPoolSetting(draft)
	case operation_setting.LoginProtectionModule:
		draft, err := operation_setting.ParseLoginProtectionUpdate(values)
		if err != nil {
			return false, err
		}
		for key, value := range values {
			prefixed[module+"."+key] = value
		}
		if err := persistOptionsTx(prefixed, audit...); err != nil {
			return false, err
		}
		operation_setting.ReplaceLoginProtectionSetting(draft)
	case "user_session_setting":
		draft := operation_setting.GetUserSessionSetting()
		if err := validateGroupFields(values, userSessionFields); err != nil {
			return false, err
		}
		if err := config.UpdateConfigFromMap(&draft, values); err != nil {
			return false, err
		}
		if err := operation_setting.ValidateUserSessionSetting(draft); err != nil {
			return false, err
		}
		for k, v := range values {
			prefixed[module+"."+k] = v
		}
		if err := persistOptionsTx(prefixed, audit...); err != nil {
			return false, err
		}
		operation_setting.ReplaceUserSessionSetting(draft)
	case "relay_timeout_setting":
		draft := operation_setting.GetRelayTimeoutSetting()
		if err := validateRelayTimeoutFields(values); err != nil {
			return false, err
		}
		if err := config.UpdateConfigFromMap(&draft, values); err != nil {
			return false, err
		}
		if err := operation_setting.ValidateRelayTimeoutSetting(draft); err != nil {
			return false, err
		}
		for k, v := range values {
			prefixed[module+"."+k] = v
		}
		if err := persistOptionsTx(prefixed, audit...); err != nil {
			return false, err
		}
		operation_setting.ReplaceRelayTimeoutSetting(draft)
	case "relay_error_display_setting":
		stored := operation_setting.GetRelayErrorDisplaySetting()
		draft := stored
		if err := validateRelayErrorDisplayFields(values); err != nil {
			return false, err
		}
		if err := config.UpdateConfigFromMap(&draft, values); err != nil {
			return false, err
		}
		// Only what this save changes is validated; stored parts the runtime
		// already skips as invalid must not block switching the feature off.
		if err := validateRelayErrorDisplaySave(stored, draft); err != nil {
			return false, err
		}
		for k, v := range values {
			prefixed[module+"."+k] = v
		}
		if err := persistOptionsTx(prefixed, audit...); err != nil {
			return false, err
		}
		operation_setting.ReplaceRelayErrorDisplaySetting(draft)
	case "veridrop_monitor_setting":
		draft := operation_setting.GetVeridropMonitorSetting()
		if err := validateGroupFieldNames(values, veridropMonitorFields); err != nil {
			return false, err
		}
		if err := config.UpdateConfigFromMap(&draft, values); err != nil {
			return false, err
		}
		if err := operation_setting.ValidateVeridropMonitorSetting(draft); err != nil {
			return false, err
		}
		for k, v := range values {
			prefixed[module+"."+k] = v
		}
		if err := persistOptionsTx(prefixed, audit...); err != nil {
			return false, err
		}
		operation_setting.ReplaceVeridropMonitorSetting(draft)
	case operation_setting.AuditSecurityModule:
		if _, err := operation_setting.ParseAuditSecurityUpdate(values); err != nil {
			return false, err
		}
		normalized, err := operation_setting.NormalizeAuditSecurityUpdateValues(values)
		if err != nil {
			return false, err
		}
		for k, v := range normalized {
			prefixed[module+"."+k] = v
		}
		if err := persistOptionsTx(prefixed, audit...); err != nil {
			return false, err
		}
		if err := config.GlobalConfig.UpdateFromMap(module, normalized); err != nil {
			return true, err
		}
	case "price_monitor_setting":
		draft := *price_monitor_setting.GetPriceMonitorSetting()
		if err := validatePriceMonitorFields(values); err != nil {
			return false, err
		}
		if err := config.UpdateConfigFromMap(&draft, values); err != nil {
			return false, err
		}
		if !draft.IsNormalized() {
			return false, fmt.Errorf("invalid price monitor configuration")
		}
		for k, v := range values {
			prefixed[module+"."+k] = v
		}
		if err := persistOptionsTx(prefixed, audit...); err != nil {
			return false, err
		}
		if err := config.GlobalConfig.UpdateFromMap(module, values); err != nil {
			return true, err
		}
	case "channel_daily_limit_setting":
		// 这个模块由 ConfigManager 的快照机制支撑（RegisterSnapshot），所以发布必须走
		// GlobalConfig.UpdateFromMap：只写 options 表不发布，正在跑的 flusher 与结算路径
		// 读到的仍是旧开关。
		draft := operation_setting.GetChannelDailyLimitSetting()
		if err := validateChannelDailyLimitFields(values); err != nil {
			return false, err
		}
		if err := config.UpdateConfigFromMap(&draft, values); err != nil {
			return false, err
		}
		if err := operation_setting.ValidateChannelDailyLimitSetting(draft); err != nil {
			return false, err
		}
		for k, v := range values {
			prefixed[module+"."+k] = v
		}
		if err := persistOptionsTx(prefixed, audit...); err != nil {
			return false, err
		}
		if err := config.GlobalConfig.UpdateFromMap(module, values); err != nil {
			return true, err
		}
	default:
		return false, fmt.Errorf("configuration module is not editable")
	}
	common.OptionMapRWMutex.Lock()
	for k, v := range prefixed {
		common.OptionMap[k] = v
	}
	common.OptionMapRWMutex.Unlock()
	if module == "db_pool_setting" {
		if err := ApplyDBPoolSetting(); err != nil {
			return true, err
		}
	}
	return true, nil
}

func validateGroupFieldNames(values map[string]string, allowed map[string]struct{}) error {
	for key := range values {
		if key == "" || strings.Contains(key, ".") {
			return fmt.Errorf("invalid configuration field")
		}
		if _, ok := allowed[key]; !ok {
			return fmt.Errorf("configuration field is not editable")
		}
	}
	return nil
}

func validateGroupFields(values map[string]string, allowed map[string]struct{}) error {
	for k, v := range values {
		if k == "" || strings.Contains(k, ".") {
			return fmt.Errorf("invalid configuration field")
		}
		if _, ok := allowed[k]; !ok {
			return fmt.Errorf("configuration field is not editable")
		}
		if strings.HasSuffix(k, "_enabled") {
			if _, err := strconv.ParseBool(v); err != nil {
				return fmt.Errorf("invalid boolean configuration value")
			}
		} else {
			if _, err := strconv.Atoi(v); err != nil {
				return fmt.Errorf("invalid integer configuration value")
			}
		}
	}
	return nil
}

func validateRelayTimeoutFields(values map[string]string) error {
	for key, value := range values {
		if _, ok := relayTimeoutFields[key]; !ok {
			return fmt.Errorf("configuration field is not editable")
		}
		if key == "enabled" {
			if _, err := strconv.ParseBool(value); err != nil {
				return fmt.Errorf("invalid boolean configuration value")
			}
			continue
		}
		if _, err := strconv.Atoi(value); err != nil {
			return fmt.Errorf("invalid integer configuration value")
		}
	}
	return nil
}

var relayErrorDisplayFields = fieldSet("enabled", "hide_upstream_errors", "default_message", "rules")

// validateRelayErrorDisplayFields checks names and the two booleans; the rules
// JSON and text limits are checked by ValidateRelayErrorDisplaySetting.
func validateRelayErrorDisplayFields(values map[string]string) error {
	if err := validateGroupFieldNames(values, relayErrorDisplayFields); err != nil {
		return err
	}
	for _, key := range []string{"enabled", "hide_upstream_errors"} {
		if value, ok := values[key]; ok {
			if _, err := strconv.ParseBool(value); err != nil {
				return fmt.Errorf("invalid boolean configuration value")
			}
		}
	}
	return nil
}

func validatePriceMonitorFields(values map[string]string) error {
	if err := validateGroupFieldNames(values, priceMonitorFields); err != nil {
		return err
	}
	for key, value := range values {
		switch key {
		case "enabled", "include_models_dev", "channel_cost_monitor_enabled":
			if _, err := strconv.ParseBool(value); err != nil {
				return fmt.Errorf("invalid boolean configuration value")
			}
		case "include_official":
			includeOfficial, err := strconv.ParseBool(value)
			if err != nil || !includeOfficial {
				return fmt.Errorf("official price comparison is required")
			}
		case "interval_minutes", "timeout_seconds",
			"upstream_log_queries_per_host", "upstream_ratio_refresh_hours", "upstream_ratio_max_age_days":
			if _, err := strconv.Atoi(value); err != nil {
				return fmt.Errorf("invalid integer configuration value")
			}
		case "custom_endpoints":
			// updateConfigFromMap 对 map 字段解析失败时是 continue，非法 JSON 会被静默丢弃、
			// option 行却照样落库，所以必须在这里显式拦下来。
			endpoints := make(map[string]string)
			if err := common.UnmarshalJsonStr(value, &endpoints); err != nil {
				return fmt.Errorf("invalid price endpoint configuration")
			}
			if _, err := price_monitor_setting.ValidateCustomEndpoints(endpoints); err != nil {
				return fmt.Errorf("invalid price endpoint configuration")
			}
		}
	}
	return nil
}

// validateChannelDailyLimitFields 逐字段校验类型。
//
// 不能复用 validateGroupFields：它把所有不以 `_enabled` 结尾的字段一律当整数，而本模块的
// 字段是 enabled(bool) / timezone(string) / retention_days(int)，套上去 enabled 和 timezone
// 都会被误判成非法整数。也不能只靠 updateConfigFromMap 兜底——它在解析失败时是 continue
// 而不是报错（setting/config/config.go），非法值会被静默丢弃，option 行却照样落库。
// timezone 的取值合法性由 ValidateChannelDailyLimitSetting 负责。
func validateChannelDailyLimitFields(values map[string]string) error {
	if err := validateGroupFieldNames(values, channelDailyLimitFields); err != nil {
		return err
	}
	for key, value := range values {
		switch key {
		case "enabled":
			if _, err := strconv.ParseBool(value); err != nil {
				return fmt.Errorf("invalid boolean configuration value")
			}
		case "retention_days":
			if _, err := strconv.Atoi(value); err != nil {
				return fmt.Errorf("invalid integer configuration value")
			}
		}
	}
	return nil
}

var rateLimitFields = fieldSet("global_api_enabled", "global_api_num", "global_api_duration_sec", "global_api_user_enabled", "global_api_user_num", "global_api_user_duration_sec", "global_web_enabled", "global_web_num", "global_web_duration_sec", "critical_enabled", "critical_num", "critical_duration_sec", "register_cooldown_enabled", "register_cooldown_num", "register_cooldown_sec", "auth_refresh_enabled", "auth_refresh_num", "auth_refresh_ip_num", "auth_refresh_duration_sec", "search_enabled", "search_num", "search_duration_sec", "log_export_enabled", "log_export_num", "log_export_duration_sec", "redis_timeout_ms")
var dbPoolFields = fieldSet("max_idle_conns", "max_open_conns", "max_lifetime_sec", "log_max_idle_conns", "log_max_open_conns")
var userSessionFields = fieldSet("active_limit", "issuance_limit", "issuance_window_sec", "revoked_retention_days", "hourly_alert_threshold")
var relayTimeoutFields = fieldSet("enabled", "response_timeout_seconds", "total_timeout_seconds", "retry_min_budget_seconds", "max_total_attempts")
var veridropMonitorFields = fieldSet(
	"enabled", "base_url", "admin_api_key", "default_mode", "default_openai_wire_api",
	"include_long_context", "include_long_context_extreme", "max_concurrent", "batch_size",
	"submit_timeout_seconds", "poll_interval_seconds", "job_timeout_seconds",
	"auto_detection_enabled", "detection_interval_minutes",
)
var priceMonitorFields = fieldSet(
	"enabled", "channel_cost_monitor_enabled", "interval_minutes", "timeout_seconds", "include_official",
	"include_models_dev", "model_whitelist", "custom_endpoints",
	"upstream_log_queries_per_host", "upstream_ratio_refresh_hours", "upstream_ratio_max_age_days",
)
var channelDailyLimitFields = fieldSet("enabled", "timezone", "retention_days")

func fieldSet(fields ...string) map[string]struct{} {
	out := make(map[string]struct{}, len(fields))
	for _, f := range fields {
		out[f] = struct{}{}
	}
	return out
}
func persistOptionsTx(values map[string]string, audit ...*AuditChanges) error {
	var receipt *AuditChanges
	if optionalAudit(audit) != nil {
		receipt = NewAuditChanges()
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	err := DB.Transaction(func(tx *gorm.DB) error {
		for _, key := range keys {
			if err := persistAuditOption(tx, key, values[key], receipt); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	BumpSyncTopic(SyncTopicOptions)
	if receipt != nil {
		audit[0].Merge(receipt)
	}
	return nil
}
