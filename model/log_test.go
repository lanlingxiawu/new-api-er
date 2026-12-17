package model

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// ---------------------------------------------------------------------------
// log.go writes/reads the `logs` table on LOG_DB (a separate PostgreSQL in this
// environment). deleteByID targets the MAIN DB, so log rows are cleaned up with
// LOG_DB-scoped helpers below. Tests scope every aggregation/count to a unique
// username / user id / channel / group so they never read sibling rows.
//
// Cross-dialect note (Rule 2): group filters use logGroupCol which is "group"
// on PostgreSQL and `group` on MySQL; these tests run against LOG_DB=PostgreSQL
// so the double-quoted reserved word is exercised. ClickHouse-only branches
// (clickHouseLogOrder in queries, sanitizeClickHouseLikePattern inside filters,
// ALTER TABLE ... DELETE) cannot run here and are noted where relevant.
// ---------------------------------------------------------------------------

func init() { gin.SetMode(gin.TestMode) }

// logCleanupUser hard-deletes every logs row for a user id on LOG_DB.
func logCleanupUser(t *testing.T, userID int) {
	t.Helper()
	t.Cleanup(func() {
		if LOG_DB != nil {
			LOG_DB.Where("user_id = ?", userID).Delete(&Log{})
		}
	})
}

// mkLogRow inserts a logs row on LOG_DB (via createLog) and cleans it up by id.
func mkLogRow(t *testing.T, mut func(l *Log)) *Log {
	t.Helper()
	requireLogDB(t)
	l := &Log{
		UserId:    nextTestID(),
		Username:  uniq("lu"),
		CreatedAt: common.GetTimestamp(),
		Type:      LogTypeConsume,
	}
	if mut != nil {
		mut(l)
	}
	require.NoError(t, createLog(l))
	id := l.Id
	t.Cleanup(func() {
		if LOG_DB != nil {
			LOG_DB.Where("id = ?", id).Delete(&Log{})
		}
	})
	return l
}

// ---------------------------------------------------------------------------
// Pure helpers
// ---------------------------------------------------------------------------

func TestClickHouseLogOrder(t *testing.T) {
	assert.Equal(t, "created_at desc, request_id desc", clickHouseLogOrder(""))
	assert.Equal(t, "logs.created_at desc, logs.request_id desc", clickHouseLogOrder("logs."))
}

func TestAssignDisplayLogIds(t *testing.T) {
	logs := []*Log{{}, {}, {}}
	assignDisplayLogIds(logs, 10)
	assert.Equal(t, 11, logs[0].Id)
	assert.Equal(t, 12, logs[1].Id)
	assert.Equal(t, 13, logs[2].Id)
}

func TestEnsureLogRequestId(t *testing.T) {
	ensureLogRequestId(nil) // nil-safe, must not panic
	l := &Log{}
	ensureLogRequestId(l)
	assert.NotEmpty(t, l.RequestId)
	l2 := &Log{RequestId: "keep"}
	ensureLogRequestId(l2)
	assert.Equal(t, "keep", l2.RequestId)
}

func TestFormatUserLogs(t *testing.T) {
	other := common.MapToJsonStr(map[string]interface{}{
		"admin_info":    map[string]interface{}{"x": 1},
		"audit_info":    map[string]interface{}{"y": 2},
		"stream_status": "done",
		"keep":          "visible",
	})
	logs := []*Log{{ChannelName: "should-clear", Other: other}}
	formatUserLogs(logs, 5)

	assert.Equal(t, "", logs[0].ChannelName)
	assert.Equal(t, 6, logs[0].Id) // startIdx(5)+0+1
	m, err := common.StrToMap(logs[0].Other)
	require.NoError(t, err)
	assert.NotContains(t, m, "admin_info")
	assert.NotContains(t, m, "audit_info")
	// stream_status stays visible to the log owner: it describes their own
	// request, not operator activity.
	assert.Equal(t, "done", m["stream_status"])
	assert.Equal(t, "visible", m["keep"])
}

func TestSanitizeClickHouseLikePattern(t *testing.T) {
	// underscore is escaped with backslash; no % -> valid
	out, err := sanitizeClickHouseLikePattern("a_b")
	require.NoError(t, err)
	assert.Equal(t, `a\_b`, out)
	// backslash doubled
	out, err = sanitizeClickHouseLikePattern(`a\b`)
	require.NoError(t, err)
	assert.Equal(t, `a\\b`, out)
	// invalid: consecutive %
	_, err = sanitizeClickHouseLikePattern("a%%b")
	assert.Error(t, err)
}

func TestBuildLogLikeCondition_NonClickHouse(t *testing.T) {
	// LOG_DB is PostgreSQL here -> the ESCAPE '!' form
	cond, pattern, err := buildLogLikeCondition("logs.model_name", "gpt%")
	require.NoError(t, err)
	assert.Equal(t, "logs.model_name LIKE ? ESCAPE '!'", cond)
	assert.Equal(t, "gpt%", pattern)
	// invalid pattern surfaces error
	_, _, err = buildLogLikeCondition("logs.model_name", "a%%b")
	assert.Error(t, err)
}

func TestApplyExplicitLogTextFilter(t *testing.T) {
	requireLogDB(t)
	base := LOG_DB.Model(&Log{})
	// empty value -> unchanged tx, no error
	tx, err := applyExplicitLogTextFilter(base, "model_name", "")
	require.NoError(t, err)
	assert.NotNil(t, tx)
	// exact value (no %) -> equality branch, no error
	tx, err = applyExplicitLogTextFilter(base, "model_name", "gpt-4o")
	require.NoError(t, err)
	assert.NotNil(t, tx)
	// fuzzy value -> LIKE branch, no error
	tx, err = applyExplicitLogTextFilter(base, "model_name", "gpt%")
	require.NoError(t, err)
	assert.NotNil(t, tx)
	// invalid fuzzy -> error, nil tx
	tx, err = applyExplicitLogTextFilter(base, "model_name", "a%%b")
	assert.Error(t, err)
	assert.Nil(t, tx)
}

// ---------------------------------------------------------------------------
// RecordLog family (writes to LOG_DB)
// ---------------------------------------------------------------------------

// countUserLogs is a small assertion helper scoped to a user id.
func countUserLogs(t *testing.T, userID int) int64 {
	t.Helper()
	var n int64
	require.NoError(t, LOG_DB.Model(&Log{}).Where("user_id = ?", userID).Count(&n).Error)
	return n
}

func firstUserLog(t *testing.T, userID int) *Log {
	t.Helper()
	var l Log
	require.NoError(t, LOG_DB.Where("user_id = ?", userID).Order("id desc").First(&l).Error)
	return &l
}

func flushRelayErrorLogsForTest(t *testing.T) {
	t.Helper()
	events := takeRelayLogBatch(relayLogKindError)
	require.NotEmpty(t, events)
	persistRelayLogEvents(events)
}

func TestRecordLog_ConsumeDisabledSkips(t *testing.T) {
	requireLogDB(t)
	u := mkUser(t, nil)
	logCleanupUser(t, u.Id)

	prev := common.LogConsumeEnabled
	common.LogConsumeEnabled = false
	t.Cleanup(func() { common.LogConsumeEnabled = prev })

	RecordLog(u.Id, LogTypeConsume, common.NewMessage("should be skipped"))
	assert.EqualValues(t, 0, countUserLogs(t, u.Id))
}

func TestRecordLog_Basic(t *testing.T) {
	requireLogDB(t)
	u := mkUser(t, nil)
	logCleanupUser(t, u.Id)

	RecordLog(u.Id, LogTypeManage, common.NewMessage("hello"))
	require.EqualValues(t, 1, countUserLogs(t, u.Id))
	l := firstUserLog(t, u.Id)
	assert.Equal(t, LogTypeManage, l.Type)
	assert.Equal(t, "hello", l.Content)
	assert.Equal(t, u.Username, l.Username) // resolved from main DB
	assert.NotEmpty(t, l.RequestId)         // auto-filled
}

// auditCleanupUser hard-deletes every audit_logs row for a user id on LOG_DB.
func auditCleanupUser(t *testing.T, userID int) {
	t.Helper()
	t.Cleanup(func() {
		if LOG_DB != nil {
			LOG_DB.Where("user_id = ?", userID).Delete(&AuditLog{})
		}
	})
}

// firstUserAuditLog returns the newest audit_logs row for a user id.
func firstUserAuditLog(t *testing.T, userID int) *AuditLog {
	t.Helper()
	var row AuditLog
	require.NoError(t, LOG_DB.Where("user_id = ?", userID).Order("id desc").First(&row).Error)
	return &row
}

func countUserAuditLogs(t *testing.T, userID int) int64 {
	t.Helper()
	var n int64
	require.NoError(t, LOG_DB.Model(&AuditLog{}).Where("user_id = ?", userID).Count(&n).Error)
	return n
}

func TestRecordLogWithAdminInfo(t *testing.T) {
	requireLogDB(t)
	u := mkUser(t, nil)
	logCleanupUser(t, u.Id)
	auditCleanupUser(t, u.Id)

	// non-manage type -> logs row whose Other carries admin_info + op
	RecordLogWithAdminInfo(u.Id, LogTypeSystem, "system op", &AuditAdminInfo{AdminID: 1, AdminUsername: "root"},
		&AuditOperation{Action: "sync"})
	l := firstUserLog(t, u.Id)
	assert.Equal(t, LogTypeSystem, l.Type)
	m, err := common.StrToMap(l.Other)
	require.NoError(t, err)
	assert.Contains(t, m, "admin_info")
	assert.Contains(t, m, "op")

	// manage type -> routed to the independent audit table, not logs
	beforeLogs := countUserLogs(t, u.Id)
	RecordLogWithAdminInfo(u.Id, LogTypeManage, "admin op", &AuditAdminInfo{AdminUsername: "root"}, nil)
	assert.Equal(t, beforeLogs, countUserLogs(t, u.Id))
	audit := firstUserAuditLog(t, u.Id)
	assert.Equal(t, AuditCategoryOperation, audit.Category)
	assert.Equal(t, "admin op", audit.Content)
	require.NotNil(t, audit.Other.AdminInfo)
	assert.Equal(t, "root", audit.Other.AdminInfo.AdminUsername)

	// consume + disabled skips
	prev := common.LogConsumeEnabled
	common.LogConsumeEnabled = false
	t.Cleanup(func() { common.LogConsumeEnabled = prev })
	before := countUserLogs(t, u.Id)
	RecordLogWithAdminInfo(u.Id, LogTypeConsume, "skip", nil, nil)
	assert.Equal(t, before, countUserLogs(t, u.Id))
}

func TestRecordLogWithAdminDetails(t *testing.T) {
	requireLogDB(t)
	u := mkUser(t, nil)
	logCleanupUser(t, u.Id)

	// details are nested under admin_info in the logs table (even for manage type)
	RecordLogWithAdminDetails(u.Id, LogTypeManage, "manual adjustment", map[string]any{"operated_by": 7})
	l := firstUserLog(t, u.Id)
	assert.Equal(t, LogTypeManage, l.Type)
	m, err := common.StrToMap(l.Other)
	require.NoError(t, err)
	admin, ok := m["admin_info"].(map[string]any)
	require.True(t, ok)
	assert.EqualValues(t, 7, admin["operated_by"])

	// no details -> empty Other
	RecordLogWithAdminDetails(u.Id, LogTypeSystem, "plain", nil)
	assert.Equal(t, "", firstUserLog(t, u.Id).Other)

	// consume + disabled skips
	prev := common.LogConsumeEnabled
	common.LogConsumeEnabled = false
	t.Cleanup(func() { common.LogConsumeEnabled = prev })
	before := countUserLogs(t, u.Id)
	RecordLogWithAdminDetails(u.Id, LogTypeConsume, "skip", map[string]any{"x": 1})
	assert.Equal(t, before, countUserLogs(t, u.Id))
}

func TestRecordLoginLog(t *testing.T) {
	requireLogDB(t)
	u := mkUser(t, nil)
	auditCleanupUser(t, u.Id)

	RecordLoginLog(u.Id, common.RoleCommonUser, u.Username, "login ok", "10.0.0.1",
		"login", map[string]any{"method": "password"},
		AuditOther{UserAgent: "go-test", LoginMethod: "password"})

	require.EqualValues(t, 1, countUserAuditLogs(t, u.Id))
	l := firstUserAuditLog(t, u.Id)
	assert.Equal(t, AuditCategoryLogin, l.Category)
	assert.Equal(t, "login", l.Action)
	assert.Equal(t, "10.0.0.1", l.Ip)
	assert.Equal(t, u.Username, l.Username)
	assert.Equal(t, "go-test", l.Other.UserAgent)
	require.NotNil(t, l.Other.Op)
	assert.Equal(t, "login", l.Other.Op.Action)
}

func TestRecordOperationAuditLog(t *testing.T) {
	requireLogDB(t)
	u := mkUser(t, nil)
	auditCleanupUser(t, u.Id)

	RecordOperationAuditLog(u.Id, common.RoleAdminUser, "did thing", "10.0.0.2", "ban_user",
		map[string]any{"target": 9},
		&AuditAdminInfo{AdminUsername: "admin"},
		&AuditRequestInfo{Route: "/api/x", Status: 200, Success: true})

	l := firstUserAuditLog(t, u.Id)
	assert.Equal(t, AuditCategoryOperation, l.Category)
	assert.Equal(t, "ban_user", l.Action)
	assert.Equal(t, u.Username, l.Username)
	require.NotNil(t, l.Other.Op)
	assert.Equal(t, "ban_user", l.Other.Op.Action)
	require.NotNil(t, l.Other.AdminInfo)
	assert.Equal(t, "admin", l.Other.AdminInfo.AdminUsername)
	require.NotNil(t, l.Other.AuditInfo)
	assert.Equal(t, "/api/x", l.Other.AuditInfo.Route)

	// no admin info -> security category
	RecordOperationAuditLog(u.Id, common.RoleCommonUser, "self change", "10.0.0.3", "update_password", nil, nil, nil)
	l = firstUserAuditLog(t, u.Id)
	assert.Equal(t, AuditCategorySecurity, l.Category)
}

func TestRecordTopupLog(t *testing.T) {
	requireLogDB(t)
	u := mkUser(t, nil)
	logCleanupUser(t, u.Id)

	RecordTopupLog(u.Id, common.NewMessage("topup 100"), "1.2.3.4", "stripe", "card")
	l := firstUserLog(t, u.Id)
	assert.Equal(t, LogTypeTopup, l.Type)
	assert.Equal(t, "1.2.3.4", l.Ip)
	m, err := common.StrToMap(l.Other)
	require.NoError(t, err)
	admin, ok := m["admin_info"].(map[string]interface{})
	require.True(t, ok)
	assert.Equal(t, "stripe", admin["payment_method"])
	assert.Equal(t, "card", admin["callback_payment_method"])
}

func TestRelayLogsAlwaysRecordClientIP(t *testing.T) {
	resetRelayLogPipelineForTest()
	previousAccepting := relayLogAccepting.Load()
	previousConsume, previousExport := common.LogConsumeEnabled, common.DataExportEnabled
	cfg := operation_setting.GetRelayLogPipelineSetting()
	previousConfig := *cfg
	common.LogConsumeEnabled, common.DataExportEnabled = true, false
	cfg.Enabled = true
	relayLogAccepting.Store(true)
	t.Cleanup(func() {
		resetRelayLogPipelineForTest()
		relayLogAccepting.Store(previousAccepting)
		common.LogConsumeEnabled, common.DataExportEnabled = previousConsume, previousExport
		*cfg = previousConfig
	})

	for _, tc := range []struct {
		name           string
		setting        *dto.UserSetting
		remoteAddr     string
		forwardedFor   string
		trustedProxies []string
		withoutRequest bool
		wantIP         string
	}{
		{name: "missing settings", remoteAddr: "203.0.113.7:5555", wantIP: "203.0.113.7"},
		{name: "default settings", setting: &dto.UserSetting{}, remoteAddr: "203.0.113.7:5555", wantIP: "203.0.113.7"},
		{name: "disabled", setting: &dto.UserSetting{RecordIpLog: false}, remoteAddr: "203.0.113.7:5555", wantIP: "203.0.113.7"},
		{name: "enabled", setting: &dto.UserSetting{RecordIpLog: true}, remoteAddr: "203.0.113.7:5555", wantIP: "203.0.113.7"},
		{name: "IPv6 disabled", setting: &dto.UserSetting{RecordIpLog: false}, remoteAddr: "[2001:db8::7]:5555", wantIP: "2001:db8::7"},
		{name: "trusted proxy disabled", setting: &dto.UserSetting{RecordIpLog: false}, remoteAddr: "127.0.0.1:5555", forwardedFor: "203.0.113.8", trustedProxies: []string{"127.0.0.1"}, wantIP: "203.0.113.8"},
		{name: "untrusted proxy disabled", setting: &dto.UserSetting{RecordIpLog: false}, remoteAddr: "198.51.100.2:5555", forwardedFor: "203.0.113.8", wantIP: "198.51.100.2"},
		{name: "without request", setting: &dto.UserSetting{RecordIpLog: true}, withoutRequest: true},
		{name: "invalid remote address", remoteAddr: "invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, engine := gin.CreateTestContext(httptest.NewRecorder())
			require.NoError(t, engine.SetTrustedProxies(tc.trustedProxies))
			if !tc.withoutRequest {
				c.Request = httptest.NewRequest("POST", "/v1/chat/completions", nil)
				c.Request.RemoteAddr = tc.remoteAddr
				c.Request.Header.Set("X-Forwarded-For", tc.forwardedFor)
			}
			if tc.setting != nil {
				common.SetContextKey(c, constant.ContextKeyUserSetting, *tc.setting)
			}
			c.Set("username", "ip-log-test")
			c.Set(common.RequestIdKey, "ip-log-request")
			c.Set(common.UpstreamRequestIdKey, "ip-log-upstream")

			require.True(t, EnqueueConsumeLog(c, 42, RecordConsumeLogParams{
				ChannelId: 7, ModelName: "test-model", Quota: 123, PromptTokens: 11, CompletionTokens: 22, IsStream: true,
			}, nil))
			RecordErrorLog(c, 42, 7, "test-model", "test-token", "upstream failed", 0, 0, true, "default", nil)
			// The queued records retain the IP after the request context is released.
			c.Request = nil
			consumeEvents := takeRelayLogBatch(relayLogKindConsume)
			errorEvents := takeRelayLogBatch(relayLogKindError)
			require.Len(t, consumeEvents, 1)
			require.Len(t, errorEvents, 1)
			for _, event := range []*relayLogEvent{consumeEvents[0], errorEvents[0]} {
				require.Equal(t, tc.wantIP, event.Log.Ip)
				require.Equal(t, "ip-log-request", event.Log.RequestId)
				require.Equal(t, "ip-log-upstream", event.Log.UpstreamRequestId)
				require.Equal(t, 42, event.Log.UserId)
				require.Equal(t, 7, event.Log.ChannelId)
			}
			require.Equal(t, LogTypeConsume, consumeEvents[0].Log.Type)
			require.Equal(t, 123, consumeEvents[0].Log.Quota)
			require.Equal(t, 11, consumeEvents[0].Log.PromptTokens)
			require.Equal(t, 22, consumeEvents[0].Log.CompletionTokens)
			require.True(t, consumeEvents[0].Log.IsStream)
			require.Equal(t, LogTypeError, errorEvents[0].Log.Type)
			require.Equal(t, "upstream failed", errorEvents[0].Log.Content)
		})
	}
}

func TestRecordErrorLog(t *testing.T) {
	requireLogDB(t)
	resetRelayLogPipelineForTest()
	relayLogAccepting.Store(true)
	t.Cleanup(func() {
		relayLogAccepting.Store(false)
		resetRelayLogPipelineForTest()
	})
	u := mkUser(t, nil)
	logCleanupUser(t, u.Id)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/v1/chat", nil)
	c.Set("username", u.Username)

	// Missing user settings must not suppress the request IP.
	c.Request.RemoteAddr = "203.0.113.7:5555"
	other := NewLogOther()
	other.SetPublic("detail", "x")
	RecordErrorLog(c, u.Id, 42, "gpt-4o", "tok-1", "boom", 7, 3, true, "grpA", other)
	flushRelayErrorLogsForTest(t)

	l := firstUserLog(t, u.Id)
	assert.Equal(t, LogTypeError, l.Type)
	assert.Equal(t, "boom", l.Content)
	assert.Equal(t, 42, l.ChannelId)
	assert.Equal(t, "gpt-4o", l.ModelName)
	assert.Equal(t, "grpA", l.Group)
	assert.True(t, l.IsStream)
	assert.Equal(t, "203.0.113.7", l.Ip)
}

func TestRecordErrorLog_RecordsIpWhenEnabled(t *testing.T) {
	requireLogDB(t)
	resetRelayLogPipelineForTest()
	relayLogAccepting.Store(true)
	t.Cleanup(func() {
		relayLogAccepting.Store(false)
		resetRelayLogPipelineForTest()
	})
	u := mkUser(t, func(usr *User) {
		usr.SetSetting(dto.UserSetting{RecordIpLog: true})
	})
	logCleanupUser(t, u.Id)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/v1/chat", nil)
	c.Request.RemoteAddr = "203.0.113.7:5555"
	c.Set("username", u.Username)
	common.SetContextKey(c, constant.ContextKeyUserSetting, dto.UserSetting{RecordIpLog: true})

	RecordErrorLog(c, u.Id, 1, "m", "tk", "err", 0, 0, false, "g", nil)
	flushRelayErrorLogsForTest(t)
	l := firstUserLog(t, u.Id)
	assert.Equal(t, "203.0.113.7", l.Ip)
}

func TestRecordConsumeLog(t *testing.T) {
	requireLogDB(t)
	u := mkUser(t, nil)
	logCleanupUser(t, u.Id)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/v1/chat", nil)
	c.Request.RemoteAddr = "203.0.113.9:5555"
	c.Set("username", u.Username)
	common.SetContextKey(c, constant.ContextKeyUserSetting, dto.UserSetting{RecordIpLog: false})

	// disabled -> returns 0, writes nothing
	prev := common.LogConsumeEnabled
	common.LogConsumeEnabled = false
	assert.Equal(t, 0, RecordConsumeLog(c, u.Id, RecordConsumeLogParams{Quota: 5}))
	assert.EqualValues(t, 0, countUserLogs(t, u.Id))
	common.LogConsumeEnabled = prev

	// enabled -> returns positive id, exact quota/token values
	id := RecordConsumeLog(c, u.Id, RecordConsumeLogParams{
		ChannelId: 3, PromptTokens: 11, CompletionTokens: 22, ModelName: "gpt-4o",
		TokenName: "tk", Quota: 1234, TokenId: 9, UseTimeSeconds: 4, IsStream: true, Group: "g",
	})
	assert.Positive(t, id)
	l := firstUserLog(t, u.Id)
	assert.Equal(t, LogTypeConsume, l.Type)
	assert.Equal(t, 1234, l.Quota)
	assert.Equal(t, 11, l.PromptTokens)
	assert.Equal(t, 22, l.CompletionTokens)
	assert.Equal(t, "203.0.113.9", l.Ip)
}

func TestRecordConsumeLog_DataExportLogsQuota(t *testing.T) {
	requireLogDB(t)
	u := mkUser(t, nil)
	logCleanupUser(t, u.Id)
	usedataResetCache(t)

	prevExport := common.DataExportEnabled
	common.DataExportEnabled = true
	t.Cleanup(func() { common.DataExportEnabled = prevExport })

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "/", nil)
	c.Set("username", u.Username)

	model := uniq("cem")
	id := RecordConsumeLog(c, u.Id, RecordConsumeLogParams{
		PromptTokens: 5, CompletionTokens: 5, ModelName: model, Quota: 100, Group: "g",
	})
	assert.Positive(t, id)

	// LogQuotaData appended one entry to the in-memory cache for this user
	CacheQuotaDataLock.Lock()
	var found *QuotaData
	for _, v := range CacheQuotaData {
		if v.UserID == u.Id && v.ModelName == model {
			found = v
		}
	}
	CacheQuotaDataLock.Unlock()
	require.NotNil(t, found)
	assert.Equal(t, 100, found.Quota)
	assert.Equal(t, 10, found.TokenUsed) // prompt+completion
}

func TestRecordTaskBillingLog(t *testing.T) {
	requireLogDB(t)
	u := mkUser(t, nil)
	tk := mkToken(t, u.Id, nil)
	logCleanupUser(t, u.Id)

	// consume + disabled -> 0
	prev := common.LogConsumeEnabled
	common.LogConsumeEnabled = false
	assert.Equal(t, 0, RecordTaskBillingLog(RecordTaskBillingLogParams{UserId: u.Id, LogType: LogTypeConsume}))
	common.LogConsumeEnabled = prev

	// normal consume with token id -> token name resolved
	id := RecordTaskBillingLog(RecordTaskBillingLogParams{
		UserId: u.Id, LogType: LogTypeConsume, Content: []*common.Message{common.NewMessage("task")}, ChannelId: 2,
		ModelName: "mj", Quota: 50, TokenId: tk.Id, Group: "g",
	})
	assert.Positive(t, id)
	l := firstUserLog(t, u.Id)
	assert.Equal(t, tk.Name, l.TokenName)
	assert.Equal(t, 50, l.Quota)
}

// ---------------------------------------------------------------------------
// Channel-name snapshots from logs
// ---------------------------------------------------------------------------

func TestGetChannelNameSnapshotsFromLogs(t *testing.T) {
	requireLogDB(t)
	chID := nextTestID()
	uid := nextTestID()
	logCleanupUser(t, uid)

	// older snapshot then newer snapshot; newest (by created_at desc) wins
	mkLogRow(t, func(l *Log) {
		l.UserId, l.ChannelId, l.CreatedAt = uid, chID, common.GetTimestamp()-100
		l.Other = common.MapToJsonStr(map[string]interface{}{"channel_name": "OldName"})
	})
	mkLogRow(t, func(l *Log) {
		l.UserId, l.ChannelId, l.CreatedAt = uid, chID, common.GetTimestamp()
		l.Other = common.MapToJsonStr(map[string]interface{}{"channel_name": "NewName"})
	})

	m := GetChannelNameSnapshotsFromLogs([]int{chID})
	assert.Equal(t, "NewName", m[chID])

	// empty / zero / duplicate ids handled
	assert.Empty(t, GetChannelNameSnapshotsFromLogs(nil))
	assert.Empty(t, GetChannelNameSnapshotsFromLogs([]int{0, 0}))

	// context variant
	m = GetChannelNameSnapshotsFromLogsWithContext(context.Background(), []int{chID, chID})
	assert.Equal(t, "NewName", m[chID])
}

// 渠道名兜底必须认得中继链路当前写出的形状。上游删掉写入点后这条链路曾整条失效：
// admin_info.channel_name 才是现在的落库位置，顶层是角色隔离之前的历史形状。
func TestGetChannelNameSnapshotsFromLogs_AdminInfoShape(t *testing.T) {
	requireLogDB(t)
	chID := nextTestID()
	uid := nextTestID()
	logCleanupUser(t, uid)

	other := NewLogOther()
	other.SetAdmin("channel_name", "AdminScopedName")
	mkLogRow(t, func(l *Log) {
		l.UserId, l.ChannelId, l.CreatedAt = uid, chID, common.GetTimestamp()
		l.Other = other.JSONString()
	})

	assert.Equal(t, "AdminScopedName", GetChannelNameSnapshotsFromLogs([]int{chID})[chID])
}

// 时间窗是这条查询唯一的上界：LIKE 不走索引且命中数凑不满 limit，
// 没有窗口就会沿 channel_id 索引扫穿整个区间并长期占住 LOG_DB 连接。
func TestGetChannelNameSnapshotsFromLogs_LookbackWindow(t *testing.T) {
	requireLogDB(t)
	chID := nextTestID()
	uid := nextTestID()
	logCleanupUser(t, uid)

	other := NewLogOther()
	other.SetAdmin("channel_name", "TooOldToScan")
	beyondWindow := common.GetTimestamp() - int64(ChannelNameSnapshotLookbackDays+1)*24*60*60
	mkLogRow(t, func(l *Log) {
		l.UserId, l.ChannelId, l.CreatedAt = uid, chID, beyondWindow
		l.Other = other.JSONString()
	})

	assert.Empty(t, GetChannelNameSnapshotsFromLogs([]int{chID}))
}

// ---------------------------------------------------------------------------
// GetAllLogs — filters, pagination, channel-name fill
// ---------------------------------------------------------------------------

func TestGetAllLogs(t *testing.T) {
	requireLogDB(t)
	uname := uniq("gal")
	uid := nextTestID()
	logCleanupUser(t, uid)
	ch := mkChannel(t, nil)
	now := common.GetTimestamp()
	grp := uniq("galg")

	// three consume logs sharing username, increasing created_at
	mkLogRow(t, func(l *Log) {
		l.UserId, l.Username, l.ModelName, l.TokenName, l.Group = uid, uname, "gpt-4o", "tkA", grp
		l.ChannelId, l.Quota, l.CreatedAt, l.RequestId = ch.Id, 10, now, "rid-1"
	})
	mkLogRow(t, func(l *Log) {
		l.UserId, l.Username, l.ModelName, l.TokenName, l.Group = uid, uname, "claude-3", "tkB", grp
		l.ChannelId, l.Quota, l.CreatedAt, l.UpstreamRequestId = ch.Id, 20, now+1, "urid-9"
	})
	mkLogRow(t, func(l *Log) {
		l.UserId, l.Username, l.Type, l.CreatedAt = uid, uname, LogTypeManage, now+2
		l.Content = "mgmt"
	})

	t.Run("all types via username filter", func(t *testing.T) {
		logs, total, err := GetAllLogs(LogFilter{Type: LogTypeUnknown, StartTimestamp: 0, EndTimestamp: 0, ModelName: "", Username: uname, TokenName: "", Channel: 0, LogId: 0, Group: "", RequestId: "", UpstreamRequestId: ""}, 0, 50)
		require.NoError(t, err)
		assert.EqualValues(t, 3, total)
		assert.Len(t, logs, 3)
		// ordered created_at desc -> the manage log (now+2) first
		assert.Equal(t, LogTypeManage, logs[0].Type)
	})

	t.Run("type filter", func(t *testing.T) {
		_, total, err := GetAllLogs(LogFilter{Type: LogTypeConsume, StartTimestamp: 0, EndTimestamp: 0, ModelName: "", Username: uname, TokenName: "", Channel: 0, LogId: 0, Group: "", RequestId: "", UpstreamRequestId: ""}, 0, 50)
		require.NoError(t, err)
		assert.EqualValues(t, 2, total)
	})

	t.Run("model exact and fuzzy", func(t *testing.T) {
		_, total, err := GetAllLogs(LogFilter{Type: LogTypeConsume, StartTimestamp: 0, EndTimestamp: 0, ModelName: "gpt-4o", Username: uname, TokenName: "", Channel: 0, LogId: 0, Group: "", RequestId: "", UpstreamRequestId: ""}, 0, 50)
		require.NoError(t, err)
		assert.EqualValues(t, 1, total)
		_, total, err = GetAllLogs(LogFilter{Type: LogTypeConsume, StartTimestamp: 0, EndTimestamp: 0, ModelName: "claude%", Username: uname, TokenName: "", Channel: 0, LogId: 0, Group: "", RequestId: "", UpstreamRequestId: ""}, 0, 50)
		require.NoError(t, err)
		assert.EqualValues(t, 1, total)
	})

	t.Run("invalid model pattern errors", func(t *testing.T) {
		_, _, err := GetAllLogs(LogFilter{Type: LogTypeConsume, StartTimestamp: 0, EndTimestamp: 0, ModelName: "a%%b", Username: uname, TokenName: "", Channel: 0, LogId: 0, Group: "", RequestId: "", UpstreamRequestId: ""}, 0, 50)
		assert.Error(t, err)
	})

	t.Run("token name filter", func(t *testing.T) {
		_, total, err := GetAllLogs(LogFilter{Type: LogTypeUnknown, StartTimestamp: 0, EndTimestamp: 0, ModelName: "", Username: uname, TokenName: "tkA", Channel: 0, LogId: 0, Group: "", RequestId: "", UpstreamRequestId: ""}, 0, 50)
		require.NoError(t, err)
		assert.EqualValues(t, 1, total)
	})

	t.Run("channel + group filters and channel-name fill", func(t *testing.T) {
		logs, total, err := GetAllLogs(LogFilter{Type: LogTypeConsume, StartTimestamp: 0, EndTimestamp: 0, ModelName: "", Username: uname, TokenName: "", Channel: ch.Id, LogId: 0, Group: grp, RequestId: "", UpstreamRequestId: ""}, 0, 50)
		require.NoError(t, err)
		assert.EqualValues(t, 2, total)
		require.NotEmpty(t, logs)
		assert.Equal(t, ch.Name, logs[0].ChannelName) // resolved from channels table
	})

	t.Run("time range", func(t *testing.T) {
		_, total, err := GetAllLogs(LogFilter{Type: LogTypeUnknown, StartTimestamp: now + 1, EndTimestamp: now + 2, ModelName: "", Username: uname, TokenName: "", Channel: 0, LogId: 0, Group: "", RequestId: "", UpstreamRequestId: ""}, 0, 50)
		require.NoError(t, err)
		assert.EqualValues(t, 2, total)
	})

	t.Run("request id filters", func(t *testing.T) {
		_, total, err := GetAllLogs(LogFilter{Type: LogTypeUnknown, StartTimestamp: 0, EndTimestamp: 0, ModelName: "", Username: uname, TokenName: "", Channel: 0, LogId: 0, Group: "", RequestId: "rid-1", UpstreamRequestId: ""}, 0, 50)
		require.NoError(t, err)
		assert.EqualValues(t, 1, total)
		_, total, err = GetAllLogs(LogFilter{Type: LogTypeUnknown, StartTimestamp: 0, EndTimestamp: 0, ModelName: "", Username: uname, TokenName: "", Channel: 0, LogId: 0, Group: "", RequestId: "", UpstreamRequestId: "urid-9"}, 0, 50)
		require.NoError(t, err)
		assert.EqualValues(t, 1, total)
	})

	t.Run("pagination offset/limit", func(t *testing.T) {
		page1, total, err := GetAllLogs(LogFilter{Type: LogTypeUnknown, StartTimestamp: 0, EndTimestamp: 0, ModelName: "", Username: uname, TokenName: "", Channel: 0, LogId: 0, Group: "", RequestId: "", UpstreamRequestId: ""}, 0, 2)
		require.NoError(t, err)
		assert.EqualValues(t, 3, total)
		assert.Len(t, page1, 2)
		page2, _, err := GetAllLogs(LogFilter{Type: LogTypeUnknown, StartTimestamp: 0, EndTimestamp: 0, ModelName: "", Username: uname, TokenName: "", Channel: 0, LogId: 0, Group: "", RequestId: "", UpstreamRequestId: ""}, 2, 2)
		require.NoError(t, err)
		assert.Len(t, page2, 1)
	})
}

// ---------------------------------------------------------------------------
// ExportLogs — batched streaming
// ---------------------------------------------------------------------------

func TestExportLogs(t *testing.T) {
	requireLogDB(t)
	enableRedis(t)
	fastExportSettings(t, nil)
	uname := uniq("exp")
	uid := nextTestID()
	logCleanupUser(t, uid)
	now := common.GetTimestamp()
	for i := 0; i < 3; i++ {
		mkLogRow(t, func(l *Log) {
			l.UserId, l.Username, l.CreatedAt, l.ModelName = uid, uname, now+int64(i), "gpt-4o"
		})
	}

	var collected int
	err := newLogExportScanner(&LogExportJob{JobID: NewLogExportJobID(), Filters: LogExportFilter{LogType: LogTypeConsume, StartTimestamp: now - 1, EndTimestamp: now + 10, ModelName: "", Username: uname, UserId: uid}}, []string{"id", "created_at"}, false, &rowCtx{}).run(context.Background(), func(batch []*Log) error {
		collected += len(batch)
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, 3, collected)

	// model fuzzy filter narrows the export
	collected = 0
	err = newLogExportScanner(&LogExportJob{JobID: NewLogExportJobID(), Filters: LogExportFilter{LogType: LogTypeConsume, StartTimestamp: now - 1, EndTimestamp: now + 10, ModelName: "gpt%", Username: uname, UserId: uid}}, []string{"id", "created_at"}, false, &rowCtx{}).run(context.Background(), func(batch []*Log) error {
		collected += len(batch)
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, 3, collected)

	// fn error is propagated
	sentinel := context.Canceled
	err = newLogExportScanner(&LogExportJob{JobID: NewLogExportJobID(), Filters: LogExportFilter{LogType: LogTypeConsume, StartTimestamp: now - 1, EndTimestamp: now + 10, ModelName: "", Username: uname, UserId: uid}}, []string{"id", "created_at"}, false, &rowCtx{}).run(context.Background(), func(batch []*Log) error {
		return sentinel
	})
	assert.ErrorIs(t, err, sentinel)

	// invalid pattern surfaces before iterating
	err = newLogExportScanner(&LogExportJob{JobID: NewLogExportJobID(), Filters: LogExportFilter{LogType: LogTypeConsume, StartTimestamp: now - 1, EndTimestamp: now + 10, ModelName: "a%%b", Username: uname, UserId: uid}}, []string{"id", "created_at"}, false, &rowCtx{}).run(context.Background(), func(batch []*Log) error { return nil })
	assert.Error(t, err)
}

// ---------------------------------------------------------------------------
// GetUserLogs
// ---------------------------------------------------------------------------

func TestGetUserLogs(t *testing.T) {
	requireLogDB(t)
	uid := nextTestID()
	uname := uniq("gul")
	logCleanupUser(t, uid)
	now := common.GetTimestamp()
	grp := uniq("gulg")

	mkLogRow(t, func(l *Log) {
		l.UserId, l.Username, l.ModelName, l.Group, l.CreatedAt, l.RequestId = uid, uname, "gpt-4o", grp, now, "urq"
		// Other carries admin_info to prove formatUserLogs strips it
		l.Other = common.MapToJsonStr(map[string]interface{}{"admin_info": map[string]interface{}{"a": 1}, "keep": "y"})
	})
	mkLogRow(t, func(l *Log) {
		l.UserId, l.Username, l.Type, l.CreatedAt = uid, uname, LogTypeManage, now+1
	})

	// all types
	logs, total, err := GetUserLogs(uid, LogFilter{Type: LogTypeUnknown, StartTimestamp: 0, EndTimestamp: 0, ModelName: "", TokenName: "", LogId: 0, Group: "", RequestId: "", UpstreamRequestId: ""}, 0, 50)
	require.NoError(t, err)
	assert.EqualValues(t, 2, total)
	require.NotEmpty(t, logs)
	// admin_info stripped by formatUserLogs
	for _, l := range logs {
		m, _ := common.StrToMap(l.Other)
		assert.NotContains(t, m, "admin_info")
	}

	// type filter
	_, total, err = GetUserLogs(uid, LogFilter{Type: LogTypeConsume, StartTimestamp: 0, EndTimestamp: 0, ModelName: "", TokenName: "", LogId: 0, Group: "", RequestId: "", UpstreamRequestId: ""}, 0, 50)
	require.NoError(t, err)
	assert.EqualValues(t, 1, total)

	// group filter (logGroupCol reserved word on PG)
	_, total, err = GetUserLogs(uid, LogFilter{Type: LogTypeUnknown, StartTimestamp: 0, EndTimestamp: 0, ModelName: "", TokenName: "", LogId: 0, Group: grp, RequestId: "", UpstreamRequestId: ""}, 0, 50)
	require.NoError(t, err)
	assert.EqualValues(t, 1, total)

	// request id filter
	_, total, err = GetUserLogs(uid, LogFilter{Type: LogTypeUnknown, StartTimestamp: 0, EndTimestamp: 0, ModelName: "", TokenName: "", LogId: 0, Group: "", RequestId: "urq", UpstreamRequestId: ""}, 0, 50)
	require.NoError(t, err)
	assert.EqualValues(t, 1, total)

	// time-range filter
	_, total, err = GetUserLogs(uid, LogFilter{Type: LogTypeUnknown, StartTimestamp: now + 1, EndTimestamp: 0, ModelName: "", TokenName: "", LogId: 0, Group: "", RequestId: "", UpstreamRequestId: ""}, 0, 50)
	require.NoError(t, err)
	assert.EqualValues(t, 1, total)
}

func TestGetLogByTokenId(t *testing.T) {
	requireLogDB(t)
	uid := nextTestID()
	tokenID := nextTestID()
	logCleanupUser(t, uid)
	mkLogRow(t, func(l *Log) {
		l.UserId, l.TokenId, l.Other = uid, tokenID, common.MapToJsonStr(map[string]interface{}{"admin_info": 1, "keep": 2})
	})

	logs, err := GetLogByTokenId(tokenID)
	require.NoError(t, err)
	require.Len(t, logs, 1)
	m, _ := common.StrToMap(logs[0].Other)
	assert.NotContains(t, m, "admin_info") // formatUserLogs applied
}

// ---------------------------------------------------------------------------
// Aggregations: GetConsumptionByChannelGroup / SumUsedQuota / SumUsedToken
// ---------------------------------------------------------------------------

func TestGetConsumptionByChannelGroup(t *testing.T) {
	requireLogDB(t)
	uid := nextTestID()
	logCleanupUser(t, uid)
	chID := nextTestID()
	grp := uniq("ccg")
	now := common.GetTimestamp()

	mkLogRow(t, func(l *Log) { l.UserId, l.ChannelId, l.Group, l.Quota, l.CreatedAt = uid, chID, grp, 30, now })
	mkLogRow(t, func(l *Log) { l.UserId, l.ChannelId, l.Group, l.Quota, l.CreatedAt = uid, chID, grp, 70, now })

	rows, err := GetConsumptionByChannelGroup(now-10, now+10)
	require.NoError(t, err)
	var mine *ChannelGroupConsumption
	for i := range rows {
		if rows[i].ChannelId == chID && rows[i].GroupName == grp {
			mine = &rows[i]
		}
	}
	require.NotNil(t, mine)
	assert.EqualValues(t, 100, mine.Quota) // 30 + 70
}

func TestSumUsedQuota(t *testing.T) {
	requireLogDB(t)
	uname := uniq("suq")
	uid := nextTestID()
	logCleanupUser(t, uid)
	now := common.GetTimestamp()
	grp := uniq("suqg")
	chID := nextTestID()

	mkLogRow(t, func(l *Log) {
		l.UserId, l.Username, l.Group, l.ChannelId = uid, uname, grp, chID
		l.Quota, l.PromptTokens, l.CompletionTokens, l.CreatedAt = 100, 10, 5, now
	})
	mkLogRow(t, func(l *Log) {
		l.UserId, l.Username, l.Group, l.ChannelId = uid, uname, grp, chID
		l.Quota, l.PromptTokens, l.CompletionTokens, l.CreatedAt = 200, 20, 5, now
	})

	stat, err := SumUsedQuota(LogTypeConsume, now-10, now+10, "", uname, "", 0, "")
	require.NoError(t, err)
	assert.Equal(t, 300, stat.Quota) // 100+200
	// rpm/tpm only count the last 60s; our rows are "now"
	assert.Equal(t, 2, stat.Rpm)
	assert.Equal(t, 40, stat.Tpm) // (10+5)+(20+5)

	// channel + group filter branch
	stat, err = SumUsedQuota(LogTypeConsume, 0, 0, "", uname, "", chID, grp)
	require.NoError(t, err)
	assert.Equal(t, 300, stat.Quota)

	// invalid model pattern -> error
	_, err = SumUsedQuota(LogTypeConsume, 0, 0, "a%%b", uname, "", 0, "")
	assert.Error(t, err)
}

func TestSumUsedToken(t *testing.T) {
	requireLogDB(t)
	uname := uniq("sut")
	uid := nextTestID()
	logCleanupUser(t, uid)
	now := common.GetTimestamp()
	model := uniq("sutm")

	mkLogRow(t, func(l *Log) {
		l.UserId, l.Username, l.ModelName, l.PromptTokens, l.CompletionTokens, l.CreatedAt = uid, uname, model, 7, 3, now
	})
	mkLogRow(t, func(l *Log) {
		l.UserId, l.Username, l.ModelName, l.PromptTokens, l.CompletionTokens, l.CreatedAt = uid, uname, model, 5, 5, now
	})

	token := SumUsedToken(LogTypeConsume, now-10, now+10, model, uname, "")
	assert.Equal(t, 20, token) // (7+3)+(5+5)
}

// 员工视角的客户日志 other 投影：root_info、audit_info 不下发；顶层渠道名称与 channel_name
// 列隐藏，只留渠道编号定位问题；admin_info 保留（重试链、拒绝原因等），但剔除平台成本
// timeout_absorbed。真实日志 id 保留。
func TestGetEmployeeCustomerLogs_StripsPrivilegedOther(t *testing.T) {
	requireLogDB(t)

	employee := mkUser(t, nil)
	customer := mkUser(t, func(u *User) { u.InviterId = employee.Id })
	ch := mkChannel(t, nil)
	logCleanupUser(t, employee.Id)
	logCleanupUser(t, customer.Id)

	other := NewLogOther()
	other.SetPublic("model_ratio", 2.5)
	other.SetAdmin("use_channel", []string{"7", "9"})
	other.SetAdmin("reject_reason", "blocked by policy")
	other.SetAdmin("timeout_absorbed", map[string]any{"absorbed_quota_min": 12})
	other.SetRoot("upstream_task_id", "task-secret")
	other.SetAudit("route", "/api/x")

	row := mkLogRow(t, func(l *Log) {
		l.UserId, l.Username, l.CreatedAt = customer.Id, customer.Username, common.GetTimestamp()
		l.ChannelId = ch.Id
		// Older error logs also carried the channel name at the top level, a key
		// LogOther no longer accepts from writers.
		stored, err := common.StrToMap(other.JSONString())
		require.NoError(t, err)
		stored["channel_name"] = "legacy top-level name"
		raw, err := common.Marshal(stored)
		require.NoError(t, err)
		l.Other = string(raw)
	})

	logs, _, err := GetEmployeeCustomerLogs(EmployeeCustomerLogFilter{
		EmployeeUserId: employee.Id, CustomerUserId: customer.Id, PageSize: 50,
	})
	require.NoError(t, err)
	require.Len(t, logs, 1)

	got, err := common.StrToMap(logs[0].Other)
	require.NoError(t, err)
	// Root-only and audit scopes never reach employees.
	assert.NotContains(t, got, "root_info")
	assert.NotContains(t, got, "audit_info")
	// The legacy top-level channel name is hidden.
	assert.NotContains(t, got, "channel_name")
	// admin_info stays (retry chain, reject reason ...) minus the platform's
	// timeout cost.
	adminInfo, ok := got["admin_info"].(map[string]any)
	require.True(t, ok, "employees keep admin_info")
	assert.Equal(t, []any{"7", "9"}, adminInfo["use_channel"])
	assert.Equal(t, "blocked by policy", adminInfo["reject_reason"])
	assert.NotContains(t, adminInfo, "timeout_absorbed")
	assert.EqualValues(t, 2.5, got["model_ratio"])

	// The channel id stays for locating problems; the name column is cleared.
	assert.Equal(t, ch.Id, logs[0].ChannelId)
	assert.Empty(t, logs[0].ChannelName)
	assert.Equal(t, row.Id, logs[0].Id)
}

// ---------------------------------------------------------------------------
// Employee/customer log scoping (split-DB path: LOG_DB != DB here)
// ---------------------------------------------------------------------------

func TestGetEmployeeCustomerLogs(t *testing.T) {
	requireLogDB(t)
	require.NotEqual(t, LOG_DB, DB, "this test targets the split-DB user-id scoping path")

	employee := mkUser(t, nil)
	cust1 := mkUser(t, func(u *User) { u.InviterId = employee.Id })
	cust2 := mkUser(t, func(u *User) { u.InviterId = employee.Id })
	// a customer excluded because it has an enabled EmployeeProfile
	excluded := mkUser(t, func(u *User) { u.InviterId = employee.Id })
	ep := &EmployeeProfile{UserId: excluded.Id, Status: CustomerStatusEnabled}
	require.NoError(t, DB.Create(ep).Error)
	deleteByID(t, &EmployeeProfile{}, ep.Id)

	ch := mkChannel(t, nil)
	logCleanupUser(t, employee.Id)
	logCleanupUser(t, cust1.Id)
	logCleanupUser(t, cust2.Id)
	logCleanupUser(t, excluded.Id)
	now := common.GetTimestamp()

	mkLogRow(t, func(l *Log) {
		l.UserId, l.Username, l.Quota, l.CreatedAt, l.PromptTokens = cust1.Id, cust1.Username, 10, now, 3
		l.ChannelId = ch.Id // employee view keeps the channel id but must not expose its name
	})
	mkLogRow(t, func(l *Log) {
		l.UserId, l.Username, l.Quota, l.CreatedAt, l.CompletionTokens = cust2.Id, cust2.Username, 20, now, 4
	})
	mkLogRow(t, func(l *Log) { l.UserId, l.Username, l.Quota, l.CreatedAt = excluded.Id, excluded.Username, 999, now })
	mkLogRow(t, func(l *Log) { l.UserId, l.Username, l.Quota, l.CreatedAt = employee.Id, employee.Username, 5, now })

	// employee scope (no specific customer) -> employee's own + cust1 + cust2, NOT excluded
	logs, total, err := GetEmployeeCustomerLogs(EmployeeCustomerLogFilter{
		EmployeeUserId: employee.Id, PageSize: 50,
	})
	require.NoError(t, err)
	assert.EqualValues(t, 3, total)
	got := map[int]bool{}
	var cust1Log *Log
	for _, l := range logs {
		got[l.UserId] = true
		if l.UserId == cust1.Id {
			cust1Log = l
		}
	}
	require.NotNil(t, cust1Log)
	require.NotEmpty(t, ch.Name)               // guard: the channel really has a name that could leak
	assert.Equal(t, ch.Id, cust1Log.ChannelId) // channel id stays visible so employees can report issues
	assert.Empty(t, cust1Log.ChannelName)      // channel name is withheld from employees
	assert.True(t, got[cust1.Id])
	assert.True(t, got[cust2.Id])
	assert.True(t, got[employee.Id])
	assert.False(t, got[excluded.Id])

	// scoped to a single customer
	_, total, err = GetEmployeeCustomerLogs(EmployeeCustomerLogFilter{
		EmployeeUserId: employee.Id, CustomerUserId: cust1.Id, PageSize: 50,
	})
	require.NoError(t, err)
	assert.EqualValues(t, 1, total)

	// employeeUserId <= 0 -> empty result set (no scope resolvable)
	logs, total, err = GetEmployeeCustomerLogs(EmployeeCustomerLogFilter{EmployeeUserId: 0, PageSize: 50})
	require.NoError(t, err)
	assert.EqualValues(t, 0, total)
	assert.Empty(t, logs)

	// SumEmployeeCustomerUsedQuota over the same scope
	stat, err := SumEmployeeCustomerUsedQuota(EmployeeCustomerLogFilter{EmployeeUserId: employee.Id})
	require.NoError(t, err)
	assert.Equal(t, 35, stat.Quota) // 10 + 20 + 5 (excluded's 999 not counted)

	// empty scope (employeeUserId <= 0) -> zero-value stat, no error
	stat, err = SumEmployeeCustomerUsedQuota(EmployeeCustomerLogFilter{EmployeeUserId: 0})
	require.NoError(t, err)
	assert.Equal(t, 0, stat.Quota)
}

// ---------------------------------------------------------------------------
// Deletion by time: CountOldLog / DeleteOldLogBatch / DeleteOldLog
// ---------------------------------------------------------------------------

func TestDeleteOldLog(t *testing.T) {
	requireLogDB(t)
	uid := nextTestID()
	logCleanupUser(t, uid)
	// pin an old, distinct timestamp far in the past & unique to this user
	oldTs := int64(1_000_000) + int64(nextTestID())
	for i := 0; i < 3; i++ {
		mkLogRow(t, func(l *Log) { l.UserId, l.CreatedAt = uid, oldTs })
	}

	ctx := context.Background()

	// count scoped to our rows only: use a where on user id via CountOldLog is
	// global, so verify our rows are counted within the threshold instead.
	n, err := countScopedOld(uid, oldTs+1)
	require.NoError(t, err)
	assert.EqualValues(t, 3, n)

	// CountOldLog counts ALL rows older than threshold; assert it sees >= ours
	total, err := CountOldLog(ctx, oldTs+1)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, total, int64(3))

	// Delete in a loop over DeleteOldLogBatch and confirm our rows are gone.
	var deleted int64
	for {
		n, err := DeleteOldLogBatch(ctx, oldTs+1, 2)
		require.NoError(t, err)
		deleted += n
		if n < 2 {
			break
		}
	}
	assert.GreaterOrEqual(t, deleted, int64(3))
	remaining, err := countScopedOld(uid, oldTs+1)
	require.NoError(t, err)
	assert.EqualValues(t, 0, remaining)

	// context already cancelled -> DeleteOldLogBatch returns ctx error
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = DeleteOldLogBatch(cancelledCtx, oldTs, 10)
	assert.Error(t, err)
}

// PostgreSQL 与默认编译的 SQLite 都会静默丢掉 DELETE 的 LIMIT，一条语句会把
// 整段区间删空，并长时间占着消费日志异步管线在用的连接与行锁。
// 这条用例锁住「一次只删 limit 行」的分批语义。
func TestDeleteOldLogBatch_HonoursBatchLimit(t *testing.T) {
	requireLogDB(t)
	uid := nextTestID()
	logCleanupUser(t, uid)
	// 真实日志落在 1.7e9 量级，这个时间带里只可能有测试自己造的行。
	oldTs := int64(5_000) + int64(nextTestID())
	for i := range 5 {
		mkLogRow(t, func(l *Log) { l.UserId, l.CreatedAt = uid, oldTs+int64(i) })
	}
	cutoff := oldTs + 10
	ctx := context.Background()

	eligible, err := CountOldLog(ctx, cutoff)
	require.NoError(t, err)
	require.GreaterOrEqual(t, eligible, int64(5))

	deleted, err := DeleteOldLogBatch(ctx, cutoff, 2)
	require.NoError(t, err)
	assert.EqualValues(t, 2, deleted, "一次只能删 limit 行")

	remaining, err := CountOldLog(ctx, cutoff)
	require.NoError(t, err)
	assert.EqualValues(t, eligible-2, remaining)

	// 删干净，不给同库里的其它用例留脏行；最后一批不足 limit 时返回实际行数，
	// 删空后返回 0，调用方的进度循环才能收敛。
	for {
		n, err := DeleteOldLogBatch(ctx, cutoff, 100)
		require.NoError(t, err)
		if n == 0 {
			break
		}
	}
	scoped, err := countScopedOld(uid, cutoff)
	require.NoError(t, err)
	assert.EqualValues(t, 0, scoped)
}

func countScopedOld(userID int, ts int64) (int64, error) {
	var n int64
	err := LOG_DB.Model(&Log{}).Where("user_id = ? AND created_at < ?", userID, ts).Count(&n).Error
	return n, err
}

func TestDeleteOldLog_PreservesTopup(t *testing.T) {
	requireLogDB(t)
	uid := nextTestID()
	logCleanupUser(t, uid)
	cutoff := int64(40)
	ctx := context.Background()
	before, err := CountOldLog(ctx, cutoff)
	require.NoError(t, err)

	for _, logType := range []int{LogTypeUnknown, LogTypeConsume, LogTypeManage, LogTypeSystem, LogTypeError, LogTypeRefund} {
		mkLogRow(t, func(l *Log) { l.UserId, l.CreatedAt, l.Type = uid, 10, logType })
	}
	mkLogRow(t, func(l *Log) { l.UserId, l.CreatedAt, l.Type = uid, 20, LogTypeTopup })
	mkLogRow(t, func(l *Log) { l.UserId, l.CreatedAt, l.Type = uid, 30, LogTypeTopup })

	total, err := CountOldLog(ctx, cutoff)
	require.NoError(t, err)
	assert.Equal(t, before+6, total)
	if before != 0 {
		t.Log("shared log database already has old deletable rows; deletion is covered by the isolated cleanup test")
		return
	}
	deleted, err := DeleteOldLogBatch(ctx, cutoff, 2)
	require.NoError(t, err)
	assert.EqualValues(t, 2, deleted)
	for {
		n, err := DeleteOldLogBatch(ctx, cutoff, 10)
		require.NoError(t, err)
		if n == 0 {
			break
		}
	}
	var types []int
	require.NoError(t, LOG_DB.Model(&Log{}).Where("user_id = ?", uid).Order("id").Pluck("type", &types).Error)
	assert.Equal(t, []int{LogTypeTopup, LogTypeTopup}, types)

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = DeleteOldLogBatch(cancelled, cutoff, 10)
	assert.Error(t, err)
	assert.Equal(t, []int{LogTypeTopup, LogTypeTopup}, types)
}

func TestGetLogTraceByRequestId(t *testing.T) {
	requireLogDB(t)
	requestID := uniq("trace-request")

	older := mkLogRow(t, func(l *Log) {
		l.RequestId = requestID
		l.UpstreamRequestId = "upstream-older"
		l.ChannelId = nextTestID()
		l.Other = `{"admin_info":{"multi_key_index":1}}`
		l.CreatedAt = common.GetTimestamp() - 1
	})
	newer := mkLogRow(t, func(l *Log) {
		l.RequestId = requestID
		l.UpstreamRequestId = "upstream-newer"
		l.ChannelId = nextTestID()
		l.Other = `{"admin_info":{"multi_key_index":2}}`
		l.CreatedAt = common.GetTimestamp()
	})

	trace, err := GetLogTraceByRequestId(requestID)
	require.NoError(t, err)
	require.NotNil(t, trace)
	assert.Equal(t, newer.RequestId, trace.RequestId)
	assert.Equal(t, newer.UpstreamRequestId, trace.UpstreamRequestId)
	assert.Equal(t, newer.ChannelId, trace.ChannelId)
	assert.Equal(t, newer.Other, trace.Other)
	assert.Zero(t, trace.UserId, "trace lookup must only project routing fields")
	assert.NotEqual(t, older.ChannelId, trace.ChannelId)

	_, err = GetLogTraceByRequestId(uniq("missing-trace"))
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
}

// The newest duplicate is picked by created_at then id, not by insertion order: a row
// inserted later can still carry an older timestamp.
func TestGetLogTraceByRequestId_PicksNewestRegardlessOfInsertOrder(t *testing.T) {
	requireLogDB(t)
	now := common.GetTimestamp()

	requestID := uniq("trace-order")
	newest := mkLogRow(t, func(l *Log) {
		l.RequestId = requestID
		l.UpstreamRequestId = "upstream-newest"
		l.CreatedAt = now
	})
	mkLogRow(t, func(l *Log) {
		l.RequestId = requestID
		l.UpstreamRequestId = "upstream-inserted-later-but-older"
		l.CreatedAt = now - 10
	})
	trace, err := GetLogTraceByRequestId(requestID)
	require.NoError(t, err)
	assert.Equal(t, newest.UpstreamRequestId, trace.UpstreamRequestId)

	tieID := uniq("trace-tie")
	mkLogRow(t, func(l *Log) {
		l.RequestId = tieID
		l.UpstreamRequestId = "upstream-lower-id"
		l.CreatedAt = now
	})
	higher := mkLogRow(t, func(l *Log) {
		l.RequestId = tieID
		l.UpstreamRequestId = "upstream-higher-id"
		l.CreatedAt = now
	})
	trace, err = GetLogTraceByRequestId(tieID)
	require.NoError(t, err)
	assert.Equal(t, higher.UpstreamRequestId, trace.UpstreamRequestId, "same second: higher id wins")
}

// On a large PostgreSQL logs table, `WHERE request_id = ? ORDER BY created_at DESC LIMIT 1`
// makes the planner walk idx_created_at_type backwards and filter every row (measured
// ~40s on 2.4M rows) instead of using idx_logs_request_id (~2ms). The lookup must therefore
// not sort on the database side.
func TestLogTraceByRequestIdQuery_DoesNotSortInDatabase(t *testing.T) {
	requireLogDB(t)
	var rows []Log
	stmt := logTraceByRequestIdQuery(LOG_DB.Session(&gorm.Session{DryRun: true}), "rid").Find(&rows).Statement
	sql := strings.ToUpper(stmt.SQL.String())
	assert.Contains(t, sql, "REQUEST_ID")
	assert.NotContains(t, sql, "ORDER BY")
	assert.Contains(t, sql, "LIMIT")
}
