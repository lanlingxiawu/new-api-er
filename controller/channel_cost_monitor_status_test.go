package controller

import (
	"context"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/stretchr/testify/assert"
)

func TestCostMonitorDisabledChannelCannotAutomaticallyRecover(t *testing.T) {
	previousEnable := common.AutomaticEnableChannelEnabled
	common.AutomaticEnableChannelEnabled = true
	t.Cleanup(func() { common.AutomaticEnableChannelEnabled = previousEnable })

	channel := &model.Channel{Status: common.ChannelStatusAutoDisabled, CostMonitorDisabledAt: 123}
	assert.False(t, service.ShouldEnableChannel(nil, channel))
	assert.Empty(t, selectChannelsForAutomaticTest([]*model.Channel{channel}, operation_setting.ChannelTestModePassiveRecovery))

	previousInterval := common.RequestInterval
	common.RequestInterval = 0
	t.Cleanup(func() { common.RequestInterval = previousInterval })
	called := false
	summary := runChannelTestWorkers(context.Background(), []*model.Channel{channel}, 1, func(context.Context, *model.Channel) channelTestSummary {
		called = true
		return channelTestSummary{Tested: 1}
	}, nil)
	assert.False(t, called)
	assert.Zero(t, summary.Tested)
}

func TestOrdinaryAutoDisabledChannelCanStillRecover(t *testing.T) {
	previousEnable := common.AutomaticEnableChannelEnabled
	common.AutomaticEnableChannelEnabled = true
	t.Cleanup(func() { common.AutomaticEnableChannelEnabled = previousEnable })

	channel := &model.Channel{Status: common.ChannelStatusAutoDisabled}
	assert.True(t, service.ShouldEnableChannel(nil, channel))
	assert.Len(t, selectChannelsForAutomaticTest([]*model.Channel{channel}, operation_setting.ChannelTestModePassiveRecovery), 1)
}
