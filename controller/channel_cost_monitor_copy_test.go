package controller

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCopyChannelDoesNotCopyCostMonitorTrip(t *testing.T) {
	database := setupModelListControllerTestDB(t)
	origin := &model.Channel{
		Name:                  "cost tripped channel",
		Key:                   "test-key",
		Models:                "gpt-test",
		Group:                 "default",
		Status:                common.ChannelStatusAutoDisabled,
		CostMonitorDisabledAt: 123,
	}
	origin.SetOtherInfo(map[string]any{"status_reason": "成本监控熔断：上游倍率 1 → 2", "status_time": int64(123)})
	require.NoError(t, database.Create(origin).Error)

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Params = gin.Params{{Key: "id", Value: fmt.Sprintf("%d", origin.Id)}}
	ctx.Request = httptest.NewRequest(http.MethodPost, "/api/channel/copy", nil)
	CopyChannel(ctx)

	var clone model.Channel
	require.NoError(t, database.Where("id <> ?", origin.Id).First(&clone).Error)
	assert.Equal(t, common.ChannelStatusManuallyDisabled, clone.Status)
	assert.Zero(t, clone.CostMonitorDisabledAt)
	assert.NotContains(t, clone.GetOtherInfo()["status_reason"], "成本监控熔断")
}
