package model

import (
	"errors"
	"math"
	"time"

	"github.com/QuantumNous/new-api/common"

	"gorm.io/gorm"
)

const (
	ChannelCostMonitorPlatformNewAPI  = "newapi"
	ChannelCostMonitorPlatformSub2API = "sub2api"

	ChannelCostMonitorStatePending  = "pending"
	ChannelCostMonitorStateOK       = "ok"
	ChannelCostMonitorStateUpdated  = "updated"
	ChannelCostMonitorStateError    = "error"
	ChannelCostMonitorStateTripped  = "tripped"
	ChannelCostMonitorStateLocked   = "locked"
	ChannelCostMonitorStateConfirm  = "confirm"
	ChannelCostMonitorStateNotSetup = "not_configured"
)

var ErrChannelCostMonitorConflict = errors.New("channel cost monitor changed concurrently")

type ChannelCostMonitor struct {
	Id                  int     `json:"id"`
	ChannelId           int     `json:"channel_id" gorm:"uniqueIndex;not null"`
	Enabled             bool    `json:"enabled" gorm:"not null"`
	Platform            string  `json:"platform" gorm:"type:varchar(16);not null"`
	ThresholdPercent    float64 `json:"threshold_percent" gorm:"not null;default:10"`
	CostLocked          bool    `json:"cost_locked" gorm:"not null"`
	InitializeCost      bool    `json:"initialize_cost" gorm:"not null"`
	BaselineRatio       float64 `json:"baseline_ratio" gorm:"not null;default:0"`
	BaselineFingerprint string  `json:"-" gorm:"type:varchar(64);not null;default:''"`
	LastRatio           float64 `json:"last_ratio" gorm:"not null;default:0"`
	LastCheckedAt       int64   `json:"last_checked_at" gorm:"bigint;not null;default:0"`
	LastSuccessAt       int64   `json:"last_success_at" gorm:"bigint;not null;default:0"`
	LastChangedAt       int64   `json:"last_changed_at" gorm:"bigint;not null;default:0"`
	TrippedAt           int64   `json:"tripped_at" gorm:"bigint;not null;default:0"`
	State               string  `json:"state" gorm:"type:varchar(16);not null"`
	LastError           string  `json:"last_error" gorm:"type:varchar(64);not null;default:''"`
	FailCount           int     `json:"fail_count" gorm:"not null;default:0"`
	Observation         string  `json:"observation" gorm:"type:text"`
	Revision            int64   `json:"revision" gorm:"bigint;not null;default:0"`
	UpdatedAt           int64   `json:"updated_at" gorm:"autoUpdateTime"`
}

type ChannelCostMonitorAutomaticUpdate struct {
	ChannelId           int
	CostRatio           float64
	ExpectedRevision    int64
	ExpectedBaseline    float64
	ObservedRatio       float64
	Fingerprint         string
	ObservedFingerprint string
	Observation         string
	Now                 int64
}

func GetChannelCostMonitor(channelId int) (*ChannelCostMonitor, error) {
	var monitor ChannelCostMonitor
	err := DB.Where("channel_id = ?", channelId).Take(&monitor).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &monitor, nil
}

func GetChannelCostMonitors(channelIds []int) (map[int]*ChannelCostMonitor, error) {
	result := make(map[int]*ChannelCostMonitor, len(channelIds))
	if len(channelIds) == 0 {
		return result, nil
	}
	var monitors []*ChannelCostMonitor
	if err := DB.Where("channel_id IN ?", channelIds).Find(&monitors).Error; err != nil {
		return nil, err
	}
	for _, monitor := range monitors {
		result[monitor.ChannelId] = monitor
	}
	return result, nil
}

func HasEnabledChannelCostMonitors() bool {
	var count int64
	if err := DB.Model(&ChannelCostMonitor{}).Where("enabled = ?", true).Count(&count).Error; err != nil {
		common.SysError("failed to check channel cost monitors: " + err.Error())
		return false
	}
	return count > 0
}

func ListEnabledChannelCostMonitors() ([]*ChannelCostMonitor, error) {
	var monitors []*ChannelCostMonitor
	err := DB.Model(&ChannelCostMonitor{}).
		Joins("JOIN channels ON channels.id = channel_cost_monitors.channel_id").
		Where("channel_cost_monitors.enabled = ? AND channels.status = ?", true, common.ChannelStatusEnabled).
		Order("channel_cost_monitors.channel_id ASC").
		Find(&monitors).Error
	return monitors, err
}

func lockChannelCostMonitorTx(tx *gorm.DB, channelId int) error {
	return tx.Model(&ChannelCostMonitor{}).Where("channel_id = ?", channelId).Updates(map[string]any{
		"cost_locked": true,
		"state":       ChannelCostMonitorStateLocked,
		"revision":    gorm.Expr("revision + 1"),
		"updated_at":  time.Now().Unix(),
	}).Error
}

func ApplyChannelCostMonitorUpdate(update ChannelCostMonitorAutomaticUpdate) error {
	if update.Now == 0 {
		update.Now = common.GetTimestamp()
	}
	if update.ObservedFingerprint == "" {
		update.ObservedFingerprint = update.Fingerprint
	}
	err := DB.Transaction(func(tx *gorm.DB) error {
		var monitor ChannelCostMonitor
		if err := tx.Where("channel_id = ?", update.ChannelId).Take(&monitor).Error; err != nil {
			return err
		}
		if !monitor.Enabled || monitor.CostLocked || monitor.BaselineRatio != update.ExpectedBaseline || monitor.BaselineFingerprint != update.Fingerprint {
			return ErrChannelCostMonitorConflict
		}
		result := tx.Model(&ChannelCostMonitor{}).
			Where("channel_id = ? AND enabled = ? AND cost_locked = ? AND baseline_ratio = ? AND baseline_fingerprint = ? AND revision = ?",
				update.ChannelId, true, false, update.ExpectedBaseline, update.Fingerprint, monitor.Revision).
			Updates(map[string]any{
				"baseline_ratio":       update.ObservedRatio,
				"baseline_fingerprint": update.ObservedFingerprint,
				"initialize_cost":      false,
				"last_ratio":           update.ObservedRatio,
				"last_checked_at":      update.Now,
				"last_success_at":      update.Now,
				"last_changed_at":      update.Now,
				"tripped_at":           0,
				"state":                ChannelCostMonitorStateUpdated,
				"last_error":           "",
				"fail_count":           0,
				"observation":          update.Observation,
				"revision":             gorm.Expr("revision + 1"),
				"updated_at":           update.Now,
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return ErrChannelCostMonitorConflict
		}
		return writeChannelCostConfig(tx, update.ChannelId, update.CostRatio, "", &update.ExpectedRevision, true, false)
	})
	if err != nil {
		return err
	}
	commitChannelCostCacheInvalidation(update.ChannelId)
	return nil
}

func DisableChannelForCostMonitor(channelId int, reason string) (bool, error) {
	if channelId <= 0 {
		return false, nil
	}
	channel, err := GetChannelById(channelId, false)
	if err != nil {
		return false, err
	}
	now := common.GetTimestamp()
	info := channel.GetOtherInfo()
	info["status_reason"] = reason
	info["status_time"] = now
	otherInfo, err := common.Marshal(info)
	if err != nil {
		return false, err
	}
	result := DB.Model(&Channel{}).
		Where("id = ? AND status = ?", channelId, common.ChannelStatusEnabled).
		Updates(map[string]any{
			"status":                   common.ChannelStatusAutoDisabled,
			"cost_monitor_disabled_at": now,
			"other_info":               string(otherInfo),
		})
	if result.Error != nil {
		return false, result.Error
	}
	if result.RowsAffected == 0 {
		return false, nil
	}
	CacheUpdateChannelCostMonitorMark(channelId, now)
	syncChannelStatusSideEffects(channelId, common.ChannelStatusAutoDisabled)
	BumpSyncTopic(SyncTopicChannels)
	return true, nil
}

func IsCostMonitorDisabled(channel *Channel) bool {
	return channel != nil && channel.Status == common.ChannelStatusAutoDisabled && channel.CostMonitorDisabledAt > 0
}

type ChannelCostMonitorObservationUpdate struct {
	State         string
	LastError     string
	Observation   string
	Ratio         *float64
	BaselineRatio *float64
	Fingerprint   string
	ResetBaseline bool
	Tripped       bool
	Now           int64
}

func RecordChannelCostMonitorObservation(expected *ChannelCostMonitor, update ChannelCostMonitorObservationUpdate) error {
	if expected == nil {
		return ErrChannelCostMonitorConflict
	}
	if update.Now == 0 {
		update.Now = common.GetTimestamp()
	}
	values := map[string]any{
		"state":           update.State,
		"last_error":      update.LastError,
		"observation":     update.Observation,
		"last_checked_at": update.Now,
		"revision":        gorm.Expr("revision + 1"),
		"updated_at":      update.Now,
	}
	if update.Ratio != nil {
		values["last_ratio"] = *update.Ratio
		values["last_success_at"] = update.Now
		values["fail_count"] = 0
	} else {
		values["fail_count"] = expected.FailCount + 1
	}
	if update.ResetBaseline {
		if update.BaselineRatio == nil {
			return ErrChannelCostMonitorConflict
		}
		values["baseline_ratio"] = *update.BaselineRatio
		values["baseline_fingerprint"] = update.Fingerprint
		values["initialize_cost"] = false
		values["last_changed_at"] = update.Now
		values["tripped_at"] = 0
	}
	if update.Tripped {
		values["tripped_at"] = update.Now
		values["last_changed_at"] = update.Now
	} else if update.State == ChannelCostMonitorStateOK || update.State == ChannelCostMonitorStateLocked {
		values["tripped_at"] = 0
	}
	result := DB.Model(&ChannelCostMonitor{}).
		Where("channel_id = ? AND revision = ? AND enabled = ? AND platform = ? AND threshold_percent = ? AND baseline_fingerprint = ?",
			expected.ChannelId, expected.Revision, expected.Enabled, expected.Platform, expected.ThresholdPercent, expected.BaselineFingerprint).
		Updates(values)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return ErrChannelCostMonitorConflict
	}
	return nil
}

type ChannelCostMonitorConfiguration struct {
	ChannelId        int
	Enabled          bool
	Platform         string
	ThresholdPercent float64
	BaselineMode     string
}

func ConfigureChannelCostMonitor(configuration ChannelCostMonitorConfiguration) (*ChannelCostMonitor, error) {
	now := common.GetTimestamp()
	var result *ChannelCostMonitor
	err := DB.Transaction(func(tx *gorm.DB) error {
		existing, err := getChannelCostMonitorTx(tx, configuration.ChannelId)
		if err != nil {
			return err
		}
		if existing == nil {
			result = &ChannelCostMonitor{
				ChannelId:        configuration.ChannelId,
				Enabled:          configuration.Enabled,
				Platform:         configuration.Platform,
				ThresholdPercent: configuration.ThresholdPercent,
				InitializeCost:   configuration.Enabled && configuration.BaselineMode == "upstream",
				State:            ChannelCostMonitorStatePending,
				UpdatedAt:        now,
			}
			return tx.Create(result).Error
		}
		values := map[string]any{
			"enabled":           configuration.Enabled,
			"platform":          configuration.Platform,
			"threshold_percent": configuration.ThresholdPercent,
			"revision":          gorm.Expr("revision + 1"),
			"updated_at":        now,
		}
		resetBaseline := configuration.Enabled && (!existing.Enabled || existing.Platform != configuration.Platform || configuration.BaselineMode == "upstream")
		if resetBaseline {
			values["baseline_ratio"] = 0
			values["baseline_fingerprint"] = ""
			values["last_ratio"] = 0
			values["last_error"] = ""
			values["fail_count"] = 0
			values["tripped_at"] = 0
			values["observation"] = ""
			values["initialize_cost"] = configuration.BaselineMode == "upstream"
			values["state"] = ChannelCostMonitorStatePending
			if configuration.BaselineMode == "upstream" {
				values["cost_locked"] = false
			}
		}
		update := tx.Model(&ChannelCostMonitor{}).
			Where("channel_id = ? AND revision = ?", configuration.ChannelId, existing.Revision).
			Updates(values)
		if update.Error != nil {
			return update.Error
		}
		if update.RowsAffected == 0 {
			return ErrChannelCostMonitorConflict
		}
		return tx.Where("channel_id = ?", configuration.ChannelId).Take(&result).Error
	})
	return result, err
}

func getChannelCostMonitorTx(tx *gorm.DB, channelId int) (*ChannelCostMonitor, error) {
	var monitor ChannelCostMonitor
	err := tx.Where("channel_id = ?", channelId).Take(&monitor).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &monitor, nil
}

func UnlockChannelCostMonitor(channelId int, fingerprint string) (*ChannelCostMonitor, error) {
	now := common.GetTimestamp()
	var result *ChannelCostMonitor
	err := DB.Transaction(func(tx *gorm.DB) error {
		monitor, err := getChannelCostMonitorTx(tx, channelId)
		if err != nil {
			return err
		}
		if monitor == nil {
			return gorm.ErrRecordNotFound
		}
		state := ChannelCostMonitorStatePending
		baseline := 0.0
		baselineFingerprint := ""
		if monitor.LastSuccessAt > 0 && monitor.BaselineFingerprint == fingerprint {
			baseline = monitor.LastRatio
			baselineFingerprint = fingerprint
			state = ChannelCostMonitorStateOK
		}
		if monitor.TrippedAt > 0 {
			state = ChannelCostMonitorStateTripped
		}
		update := tx.Model(&ChannelCostMonitor{}).
			Where("channel_id = ? AND revision = ?", channelId, monitor.Revision).
			Updates(map[string]any{
				"cost_locked":          false,
				"initialize_cost":      false,
				"baseline_ratio":       baseline,
				"baseline_fingerprint": baselineFingerprint,
				"state":                state,
				"last_error":           "",
				"revision":             gorm.Expr("revision + 1"),
				"updated_at":           now,
			})
		if update.Error != nil {
			return update.Error
		}
		if update.RowsAffected == 0 {
			return ErrChannelCostMonitorConflict
		}
		return tx.Where("channel_id = ?", channelId).Take(&result).Error
	})
	return result, err
}

func ConfirmChannelCostMonitor(channelId int, ratio float64, fingerprint string, enableChannel bool) (*ChannelCostMonitor, error) {
	if err := validateChannelCostRatio(ratio); err != nil {
		return nil, err
	}
	now := common.GetTimestamp()
	var result *ChannelCostMonitor
	channelStatus := 0
	err := DB.Transaction(func(tx *gorm.DB) error {
		monitor, err := getChannelCostMonitorTx(tx, channelId)
		if err != nil {
			return err
		}
		if monitor == nil {
			return gorm.ErrRecordNotFound
		}
		config := ChannelCostConfig{ChannelId: channelId, CostRatio: channelCostDefaultRatio}
		if err := tx.Where("channel_id = ?", channelId).Take(&config).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		newCost := ratio
		if monitor.BaselineRatio > 0 {
			newCost = config.CostRatio * ratio / monitor.BaselineRatio
		}
		newCost = math.Round(newCost*1e6) / 1e6
		if err := writeChannelCostConfig(tx, channelId, newCost, "", &config.Revision, true, false); err != nil {
			return err
		}
		state := ChannelCostMonitorStateUpdated
		if monitor.CostLocked {
			state = ChannelCostMonitorStateLocked
		}
		update := tx.Model(&ChannelCostMonitor{}).
			Where("channel_id = ? AND revision = ?", channelId, monitor.Revision).
			Updates(map[string]any{
				"baseline_ratio":       ratio,
				"baseline_fingerprint": fingerprint,
				"initialize_cost":      false,
				"last_ratio":           ratio,
				"last_checked_at":      now,
				"last_success_at":      now,
				"last_changed_at":      now,
				"tripped_at":           0,
				"state":                state,
				"last_error":           "",
				"fail_count":           0,
				"revision":             gorm.Expr("revision + 1"),
				"updated_at":           now,
			})
		if update.Error != nil {
			return update.Error
		}
		if update.RowsAffected == 0 {
			return ErrChannelCostMonitorConflict
		}
		var channel Channel
		if err := lockForUpdate(tx).Where("id = ?", channelId).Take(&channel).Error; err != nil {
			return err
		}
		channelStatus = channel.Status
		info := channel.GetOtherInfo()
		info["status_reason"] = ""
		info["status_time"] = now
		otherInfo, err := common.Marshal(info)
		if err != nil {
			return err
		}
		channelValues := map[string]any{"cost_monitor_disabled_at": 0, "other_info": string(otherInfo)}
		if enableChannel {
			channelValues["status"] = common.ChannelStatusEnabled
			channelStatus = common.ChannelStatusEnabled
		}
		if err := tx.Model(&Channel{}).Where("id = ?", channelId).Updates(channelValues).Error; err != nil {
			return err
		}
		return tx.Where("channel_id = ?", channelId).Take(&result).Error
	})
	if err != nil {
		return nil, err
	}
	CacheUpdateChannelCostMonitorMark(channelId, 0)
	if channelStatus != 0 {
		syncChannelStatusSideEffects(channelId, channelStatus)
	}
	BumpSyncTopic(SyncTopicChannels)
	commitChannelCostCacheInvalidation(channelId)
	return result, nil
}

func AdoptChannelCostUpstreamRatio(channelId int, ratio float64, expectedRevision int64, fingerprint string, audit ...*AuditChanges) error {
	if err := validateChannelCostRatio(ratio); err != nil {
		return err
	}
	now := common.GetTimestamp()
	err := DB.Transaction(func(tx *gorm.DB) error {
		if err := writeChannelCostConfig(tx, channelId, ratio, "", &expectedRevision, true, false, audit...); err != nil {
			return err
		}
		monitor, err := getChannelCostMonitorTx(tx, channelId)
		if err != nil || monitor == nil {
			return err
		}
		result := tx.Model(&ChannelCostMonitor{}).
			Where("channel_id = ? AND revision = ?", channelId, monitor.Revision).
			Updates(map[string]any{
				"cost_locked":          false,
				"initialize_cost":      false,
				"baseline_ratio":       ratio,
				"baseline_fingerprint": fingerprint,
				"last_ratio":           ratio,
				"last_checked_at":      now,
				"last_success_at":      now,
				"last_changed_at":      now,
				"tripped_at":           0,
				"state":                ChannelCostMonitorStateUpdated,
				"last_error":           "",
				"fail_count":           0,
				"revision":             gorm.Expr("revision + 1"),
				"updated_at":           now,
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return ErrChannelCostMonitorConflict
		}
		return nil
	})
	if err != nil {
		return err
	}
	commitChannelCostCacheInvalidation(channelId)
	return nil
}
