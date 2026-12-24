package operation_setting

import "github.com/QuantumNous/new-api/setting/config"

const (
	PostDisconnectDrainScopeNearTerminal  = "near_terminal"
	PostDisconnectDrainScopeAnyDisconnect = "any_disconnect"

	DefaultPostDisconnectDrainTimeoutMs      = 5000
	DefaultPostDisconnectDrainShortTimeoutMs = 500
	DefaultPostDisconnectDrainMaxConcurrent  = 512
)

// StreamUsageSetting controls stream usage recovery on near-terminal client
// disconnects and billed online stream errors through a single toggle.
type StreamUsageSetting struct {
	Enabled bool `json:"enabled"`
}

var streamUsageSetting = StreamUsageSetting{
	Enabled: false,
}

var streamUsageSettingSnapshot config.Snapshot[StreamUsageSetting]

func init() {
	config.GlobalConfig.RegisterSnapshot("stream_usage_setting", &streamUsageSetting, publishStreamUsageSetting)
}

func publishStreamUsageSetting() {
	streamUsageSettingSnapshot.Publish(streamUsageSetting)
}

func GetStreamUsageSetting() StreamUsageSetting {
	return *streamUsageSettingSnapshot.Load()
}

func StreamUsageRecoveryEnabled() bool {
	return GetStreamUsageSetting().Enabled
}

func ReplaceStreamUsageSetting(s StreamUsageSetting) {
	config.WithConfigDraft(func() {
		streamUsageSetting = s
		publishStreamUsageSetting()
	})
}
