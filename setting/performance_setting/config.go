package performance_setting

import (
	"fmt"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/config"
	"strconv"
	"strings"
)

// PerformanceSetting 性能设置配置
type PerformanceSetting struct {
	ImageReencodeConcurrency int  `json:"image_reencode_concurrency"`
	StrictRequestJSONEnabled bool `json:"strict_request_json_enabled"`
	BodyGovernanceEnabled    bool `json:"body_governance_enabled"`
	BodyMemoryBudgetMB       int  `json:"body_memory_budget_mb"`
	// DiskCacheEnabled 是否启用磁盘缓存（磁盘换内存）
	DiskCacheEnabled bool `json:"disk_cache_enabled"`
	// DiskCacheThresholdMB 触发磁盘缓存的请求体大小阈值（MB）
	DiskCacheThresholdMB int `json:"disk_cache_threshold_mb"`
	// DiskCacheMaxSizeMB 磁盘缓存最大总大小（MB）
	DiskCacheMaxSizeMB int `json:"disk_cache_max_size_mb"`
	// DiskCachePath 磁盘缓存目录
	DiskCachePath string `json:"disk_cache_path"`

	// MonitorEnabled 是否启用性能监控
	MonitorEnabled bool `json:"monitor_enabled"`
	// MonitorCPUThreshold CPU 使用率阈值（%）
	MonitorCPUThreshold int `json:"monitor_cpu_threshold"`
	// MonitorMemoryThreshold 内存使用率阈值（%）
	MonitorMemoryThreshold int `json:"monitor_memory_threshold"`
	// MonitorDiskThreshold 磁盘使用率阈值（%）
	MonitorDiskThreshold int `json:"monitor_disk_threshold"`
}

// 默认配置
var performanceSetting = PerformanceSetting{
	DiskCacheEnabled:     false,
	DiskCacheThresholdMB: 10,   // 超过 10MB 使用磁盘缓存
	DiskCacheMaxSizeMB:   1024, // 最大 1GB 磁盘缓存
	DiskCachePath:        "",   // 空表示使用系统临时目录

	MonitorEnabled:         true,
	MonitorCPUThreshold:    90,
	MonitorMemoryThreshold: 90,
	MonitorDiskThreshold:   95,
}

func init() {
	// 注册到全局配置管理器
	config.GlobalConfig.RegisterSnapshot("performance_setting", &performanceSetting, publishPerformanceSetting)
	// 同步初始配置到 common 包
}

// syncToCommon 将配置同步到 common 包
var performanceSnapshot config.Snapshot[PerformanceSetting]

func publishPerformanceSetting() {
	if ValidatePerformanceSetting(performanceSetting) != nil {
		return
	}
	performanceSnapshot.Publish(performanceSetting)
	common.ImageEncoders.SetLimit(performanceSetting.ImageReencodeConcurrency)
	common.SetRequestValidationConfig(common.RequestValidationConfig{
		StrictJSONEnabled: performanceSetting.StrictRequestJSONEnabled,
	})
	common.SetDiskCacheConfig(common.DiskCacheConfig{
		GovernanceEnabled: performanceSetting.BodyGovernanceEnabled,
		MemoryBudgetMB:    performanceSetting.BodyMemoryBudgetMB,
		Enabled:           performanceSetting.DiskCacheEnabled,
		ThresholdMB:       performanceSetting.DiskCacheThresholdMB,
		MaxSizeMB:         performanceSetting.DiskCacheMaxSizeMB,
		Path:              performanceSetting.DiskCachePath,
	})

	common.SetPerformanceMonitorConfig(common.PerformanceMonitorConfig{
		Enabled:         performanceSetting.MonitorEnabled,
		CPUThreshold:    performanceSetting.MonitorCPUThreshold,
		MemoryThreshold: performanceSetting.MonitorMemoryThreshold,
		DiskThreshold:   performanceSetting.MonitorDiskThreshold,
	})
}

// GetPerformanceSetting 获取性能设置
func GetPerformanceSetting() *PerformanceSetting {
	value := *performanceSnapshot.Load()
	return &value
}

// UpdateAndSync 更新配置并同步到 common 包
// 当配置从数据库加载后，需要调用此函数同步
func UpdateAndSync() {
	config.WithConfigDraft(publishPerformanceSetting)
}

// GetCacheStats 获取缓存统计信息（代理到 common 包）
func GetCacheStats() common.DiskCacheStats {
	return common.GetDiskCacheStats()
}

// ResetStats 重置统计信息
func ResetStats() {
	common.ResetDiskCacheStats()
}

func ValidatePerformanceSetting(value PerformanceSetting) error {
	if value.ImageReencodeConcurrency < 0 || value.ImageReencodeConcurrency > 256 {
		return fmt.Errorf("image reencode concurrency must be between 0 and 256")
	}
	if value.BodyMemoryBudgetMB < 0 || int64(value.BodyMemoryBudgetMB) > (1<<43)-1 {
		return fmt.Errorf("invalid body memory budget")
	}
	if value.BodyGovernanceEnabled && value.BodyMemoryBudgetMB == 0 {
		return fmt.Errorf("body memory budget is required")
	}
	if value.BodyGovernanceEnabled && (value.DiskCacheMaxSizeMB < 0 || value.DiskCacheThresholdMB < 0) {
		return fmt.Errorf("invalid disk cache budget")
	}
	return nil
}

func ParsePerformanceUpdate(values map[string]string) (PerformanceSetting, error) {
	draft := *GetPerformanceSetting()
	for key, value := range values {
		switch key {
		case "disk_cache_path":
			continue
		case "strict_request_json_enabled", "body_governance_enabled", "disk_cache_enabled", "monitor_enabled":
			if _, err := strconv.ParseBool(value); err != nil {
				return draft, err
			}
		case "image_reencode_concurrency", "body_memory_budget_mb", "disk_cache_threshold_mb", "disk_cache_max_size_mb", "monitor_cpu_threshold", "monitor_memory_threshold", "monitor_disk_threshold":
			if _, err := strconv.Atoi(value); err != nil {
				return draft, err
			}
		default:
			return draft, fmt.Errorf("configuration field is not editable")
		}
	}
	normalized := make(map[string]string, len(values))
	for key, value := range values {
		if strings.HasSuffix(key, "_enabled") {
			b, _ := strconv.ParseBool(value)
			value = strconv.FormatBool(b)
		}
		normalized[key] = value
	}
	if err := config.UpdateConfigFromMap(&draft, normalized); err != nil {
		return draft, err
	}
	return draft, ValidatePerformanceSetting(draft)
}

func ReplacePerformanceSetting(value PerformanceSetting) {
	if ValidatePerformanceSetting(value) != nil {
		return
	}
	config.WithConfigDraft(func() { performanceSetting = value; publishPerformanceSetting() })
}
