package controller

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestGetLogByKeyRequestIdQueryContract(t *testing.T) {
	gin.SetMode(gin.TestMode)

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.Log{}))
	prevLogDB := model.LOG_DB
	model.LOG_DB = db
	t.Cleanup(func() { model.LOG_DB = prevLogDB })

	require.NoError(t, db.Create(&model.Log{
		UserId:           1,
		TokenId:          77,
		Type:             model.LogTypeConsume,
		ModelName:        "gpt-5",
		PromptTokens:     1000,
		CompletionTokens: 200,
		RequestId:        "req-exact-1",
		ChannelName:      "internal-chan",
		CreatedAt:        1700000100,
		Other:            `{"cache_tokens":800,"admin_info":{"secret":1}}`,
	}).Error)
	require.NoError(t, db.Create(&model.Log{
		UserId:           2,
		TokenId:          88,
		Type:             model.LogTypeConsume,
		ModelName:        "gpt-5",
		PromptTokens:     9999,
		CompletionTokens: 9999,
		RequestId:        "req-foreign-88",
		CreatedAt:        1700000200,
	}).Error)

	call := func(query string, tokenID int) (int, map[string]any) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/log/token"+query, nil)
		if tokenID > 0 {
			c.Set("token_id", tokenID)
		}
		GetLogByKey(c)
		var resp map[string]any
		require.NoError(t, common.Unmarshal(rec.Body.Bytes(), &resp))
		return rec.Code, resp
	}

	t.Run("single_request_id_returns_sanitized_row", func(t *testing.T) {
		code, resp := call("?request_id=req-exact-1&type=2", 77)
		assert.Equal(t, http.StatusOK, code)
		assert.Equal(t, true, resp["success"])
		data, ok := resp["data"].([]any)
		require.True(t, ok)
		require.Len(t, data, 1)
		row := data[0].(map[string]any)
		assert.Equal(t, "req-exact-1", row["request_id"])
		assert.Equal(t, float64(1000), row["prompt_tokens"])
		assert.Equal(t, float64(200), row["completion_tokens"])
		assert.Empty(t, row["channel_name"])
		assert.NotContains(t, row["other"], "admin_info")
	})

	t.Run("cross_token_request_id_returns_empty_array", func(t *testing.T) {
		_, resp := call("?request_id=req-foreign-88", 77)
		assert.Equal(t, true, resp["success"])
		data, ok := resp["data"].([]any)
		require.True(t, ok)
		assert.Empty(t, data)
	})

	t.Run("batch_50_accepted_and_51_rejected", func(t *testing.T) {
		ids50 := make([]string, 50)
		for i := range ids50 {
			ids50[i] = fmt.Sprintf("r-%d", i)
		}
		_, resp50 := call("?request_ids="+strings.Join(ids50, ","), 77)
		assert.Equal(t, true, resp50["success"])

		ids51 := append(ids50, "r-50")
		_, resp51 := call("?request_ids="+strings.Join(ids51, ","), 77)
		assert.Equal(t, false, resp51["success"])
	})

	t.Run("overlong_request_id_and_invalid_type_rejected", func(t *testing.T) {
		_, respLong := call("?request_id="+strings.Repeat("a", model.MaxTokenLogRequestIDLength+1), 77)
		assert.Equal(t, false, respLong["success"])

		_, respType := call("?request_id=req-exact-1&type=notanint", 77)
		assert.Equal(t, false, respType["success"])

		_, respEmpty := call("?request_ids=,,,", 77)
		assert.Equal(t, false, respEmpty["success"])
	})
}
