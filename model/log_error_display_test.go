package model

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRecordErrorLogCapturesRequestGroupBeforeEnqueue(t *testing.T) {
	resetRelayLogPipelineForTest()
	previousAccepting := relayLogAccepting.Load()
	cfg := operation_setting.GetRelayLogPipelineSetting()
	previousConfig := *cfg
	cfg.Enabled = true
	relayLogAccepting.Store(true)
	t.Cleanup(func() {
		resetRelayLogPipelineForTest()
		relayLogAccepting.Store(previousAccepting)
		*cfg = previousConfig
	})
	// Capture even while masking is disabled, so future rules cover these rows.
	withLiveRelayErrorDisplay(t, operation_setting.RelayErrorDisplaySetting{})
	for _, tc := range []struct {
		name, using, auto, want string
		seeded                  bool
	}{
		{"concrete", "vip", "", "vip", false},
		{"auto", "auto", "vip", "vip", false},
		{"unresolved", "auto", "", "", false},
		{"no validated group", "", "", "", false},
		{"preserve terminal group", "default", "next", "vip", true},
		{"preserve terminal unknown", "vip", "next", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			common.SetContextKey(c, constant.ContextKeyUsingGroup, tc.using)
			common.SetContextKey(c, constant.ContextKeyAutoGroup, tc.auto)
			common.SetContextKey(c, constant.ContextKeyUserGroup, "registered-group")
			var other *LogOther
			if tc.seeded {
				other = NewLogOther()
				other.SetAdmin(operation_setting.RelayErrorGroupKey, tc.want)
			}
			RecordErrorLog(c, 42, 7, "m", "t", "upstream failed", 0, 0, true, "public-group", other)
			common.SetContextKey(c, constant.ContextKeyAutoGroup, "changed-after-enqueue")
			events := takeRelayLogBatch(relayLogKindError)
			require.Len(t, events, 1)
			row := events[0].Log
			assert.Equal(t, "public-group", row.Group)
			admin := parseLogOtherFields(row.Other).object(logOtherAdminInfoKey)
			raw, exists := admin[operation_setting.RelayErrorGroupKey]
			require.True(t, exists)
			value, ok := rawJSONString(raw)
			require.True(t, ok)
			assert.Equal(t, tc.want, value)
			assert.NotContains(t, formatLogOtherJSON(row.Other, logOtherVisibilityUser), operation_setting.RelayErrorGroupKey)
		})
	}
}

func withLiveRelayErrorDisplay(t *testing.T, setting operation_setting.RelayErrorDisplaySetting) {
	t.Helper()
	previous := operation_setting.GetRelayErrorDisplaySetting()
	operation_setting.ReplaceRelayErrorDisplaySetting(setting)
	t.Cleanup(func() { operation_setting.ReplaceRelayErrorDisplaySetting(previous) })
}

func TestUserErrorLogs_RequestGroupSnapshotAndLegacyFallback(t *testing.T) {
	withLiveRelayErrorDisplay(t, operation_setting.RelayErrorDisplaySetting{Enabled: true, Rules: `[
		{"groups":["vip"],"source":"any","action":"replace","message":"VIP busy"},
		{"source":"any","action":"replace","message":"Global busy"}
	]`})
	previous := userLogLanguage
	userLogLanguage = func(int) string { return "en" }
	t.Cleanup(func() { userLogLanguage = previous })
	for _, tc := range []struct{ name, group, admin, want string }{
		{"legacy concrete group", "vip", `{}`, "VIP busy"},
		{"legacy auto is unknown", "auto", `{}`, "Global busy"},
		{"legacy empty is unknown", "", `{}`, "Global busy"},
		{"snapshot resolves auto", "auto", `{"relay_error_group":"vip"}`, "VIP busy"},
		{"snapshot wins over public group", "vip", `{"relay_error_group":"default"}`, "Global busy"},
		{"explicit unknown never falls back", "vip", `{"relay_error_group":""}`, "Global busy"},
		{"corrupt snapshot never falls back", "vip", `{"relay_error_group":5}`, "Global busy"},
		{"null snapshot never falls back", "vip", `{"relay_error_group":null}`, "Global busy"},
		{"corrupt metadata never falls back", "vip", `5`, "Global busy"},
		{"unreadable metadata never falls back", "vip", `{"relay_error_group":`, "Global busy"},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(tc.name+fmt.Sprint(stream), func(t *testing.T) {
				log := &Log{Type: LogTypeError, Group: tc.group, RequestId: "group-log", Content: "original quota"}
				if stream {
					log.Other = `{"error_code":"upstream_stream_error","stream_result":{"failed":true},"admin_info":` + tc.admin + `}`
				} else {
					log.Other = `{"error_type":"openai_error","error_code":"quota","status_code":403,"admin_info":` + tc.admin + `}`
				}
				assert.Equal(t, tc.want+" (request id: group-log)", MaskErrorLogContentForUser(log, "en"))
				assert.Equal(t, "original quota", log.Content, "export does not mutate the original row")
				formatUserLogs([]*Log{log}, 0)
				assert.Equal(t, tc.want+" (request id: group-log)", log.Content)
				assert.Equal(t, tc.group, log.Group)
				assert.NotContains(t, log.Other, "relay_error_group")
				assert.NotContains(t, log.Other, "admin_info")
			})
		}
	}
	for _, group := range []string{"vip", "default", "auto"} {
		log := streamFailedConsumeLog()
		log.Group = group
		formatUserLogs([]*Log{log}, 0)
		want := "Global busy"
		if group == "vip" {
			want = "VIP busy"
		}
		assert.Equal(t, want, streamStatusOf(t, log)["end_error"])
		assert.Equal(t, "模型倍率 1", log.Content)
	}
}

func upstreamErrorLog() *Log {
	return &Log{
		Type:      LogTypeError,
		Content:   "token quota is not enough, token remain quota: $0.000002 (request id: rid-1)",
		RequestId: "rid-1",
		Other:     `{"error_type":"openai_error","error_code":"pre_consume_token_quota_failed","status_code":403,"stream_diagnostic":{"body_head_base64":"eyJ1cHN0cmVhbSI6MX0="},"admin_info":{"use_channel":["7"]}}`,
	}
}

func TestFormatUserLogs_MasksUpstreamErrorWhenEnabled(t *testing.T) {
	withLiveRelayErrorDisplay(t, operation_setting.RelayErrorDisplaySetting{Enabled: true, HideUpstreamErrors: true, DefaultMessage: "服务暂时不可用"})
	log := upstreamErrorLog()
	// Every list read goes through Find, whose AfterFind hook removes the
	// captured upstream bytes before masking sees the row.
	require.NoError(t, log.AfterFind(nil))
	logs := []*Log{log}
	formatUserLogs(logs, 0)

	assert.Equal(t, "服务暂时不可用 (request id: rid-1)", logs[0].Content)
	other, err := common.StrToMap(logs[0].Other)
	require.NoError(t, err)
	assert.Equal(t, "upstream_error", other["error_code"])
	assert.Equal(t, "new_api_error", other["error_type"])
	assert.NotContains(t, other, "stream_diagnostic", "captured upstream bytes are not shown to users")
	assert.NotContains(t, other, "admin_info")
}

func TestFormatUserLogs_ErrorLogUnchangedWhenDisabled(t *testing.T) {
	withLiveRelayErrorDisplay(t, operation_setting.RelayErrorDisplaySetting{Enabled: false, HideUpstreamErrors: true})
	log := upstreamErrorLog()
	original := log.Content
	formatUserLogs([]*Log{log}, 0)
	assert.Equal(t, original, log.Content)
	other, err := common.StrToMap(log.Other)
	require.NoError(t, err)
	assert.Equal(t, "pre_consume_token_quota_failed", other["error_code"])
}

func TestFormatUserLogs_ConsumeLogsNeverMasked(t *testing.T) {
	withLiveRelayErrorDisplay(t, operation_setting.RelayErrorDisplaySetting{Enabled: true, HideUpstreamErrors: true})
	log := &Log{Type: LogTypeConsume, Content: "模型倍率 1", Other: `{"error_type":"openai_error"}`}
	formatUserLogs([]*Log{log}, 0)
	assert.Equal(t, "模型倍率 1", log.Content)
}

// A stream that failed after output is settled as a consume log; the legacy
// stream path records the upstream's error text in stream_status. With upstream
// errors hidden, the user must not read it there either.
func streamFailedConsumeLog() *Log {
	return &Log{
		Type:    LogTypeConsume,
		Content: "模型倍率 1",
		Other:   `{"stream_status":{"status":"error","end_reason":"upstream_error","end_error":"upstream: No available channel for model x under group ChatGPT_AZ","error_count":1,"errors":["token remain quota: $0.000002"]}}`,
	}
}

func streamStatusOf(t *testing.T, log *Log) map[string]interface{} {
	t.Helper()
	other, err := common.StrToMap(log.Other)
	require.NoError(t, err)
	status, ok := other["stream_status"].(map[string]interface{})
	require.True(t, ok)
	return status
}

func TestFormatUserLogs_MasksStreamStatusErrorsWhenHidden(t *testing.T) {
	withLiveRelayErrorDisplay(t, operation_setting.RelayErrorDisplaySetting{Enabled: true, HideUpstreamErrors: true, DefaultMessage: "服务暂时不可用"})
	log := streamFailedConsumeLog()
	formatUserLogs([]*Log{log}, 0)

	assert.Equal(t, "模型倍率 1", log.Content, "consume content is ours, never rewritten")
	status := streamStatusOf(t, log)
	assert.Equal(t, "服务暂时不可用", status["end_error"])
	assert.Equal(t, []interface{}{"服务暂时不可用"}, status["errors"])
	assert.Equal(t, "upstream_error", status["end_reason"], "the local classification stays")
	assert.Equal(t, float64(1), status["error_count"])
}

// Rules apply as to any upstream error: keep leaves the text, replace uses the rule.
func TestFormatUserLogs_StreamStatusFollowsRules(t *testing.T) {
	rules := `[{"source":"upstream","keywords":["quota"],"action":"replace","message":"服务繁忙"},{"source":"any","keywords":["no available channel"],"action":"keep"}]`
	withLiveRelayErrorDisplay(t, operation_setting.RelayErrorDisplaySetting{Enabled: true, HideUpstreamErrors: false, Rules: rules})
	log := streamFailedConsumeLog()
	formatUserLogs([]*Log{log}, 0)

	status := streamStatusOf(t, log)
	assert.Equal(t, "upstream: No available channel for model x under group ChatGPT_AZ", status["end_error"])
	assert.Equal(t, []interface{}{"服务繁忙"}, status["errors"])
}

func TestFormatUserLogs_StreamStatusUnchangedWhenDisabled(t *testing.T) {
	withLiveRelayErrorDisplay(t, operation_setting.RelayErrorDisplaySetting{Enabled: false, HideUpstreamErrors: true})
	log := streamFailedConsumeLog()
	formatUserLogs([]*Log{log}, 0)
	status := streamStatusOf(t, log)
	assert.Equal(t, "upstream: No available channel for model x under group ChatGPT_AZ", status["end_error"])
	assert.Equal(t, []interface{}{"token remain quota: $0.000002"}, status["errors"])
}

// A healthy stream has no error text; nothing is added.
func TestFormatUserLogs_StreamStatusWithoutErrorsUntouched(t *testing.T) {
	withLiveRelayErrorDisplay(t, operation_setting.RelayErrorDisplaySetting{Enabled: true, HideUpstreamErrors: true})
	log := &Log{Type: LogTypeConsume, Other: `{"stream_status":{"status":"ok","end_reason":"done"}}`}
	formatUserLogs([]*Log{log}, 0)
	status := streamStatusOf(t, log)
	assert.NotContains(t, status, "end_error")
	assert.NotContains(t, status, "errors")
}

// With no fallback text configured, the built-in one is shown in the user's own
// language; the language is looked up once per page.
func TestFormatUserLogs_BuiltInFallbackInUserLanguage(t *testing.T) {
	require.NoError(t, i18n.Init())
	withLiveRelayErrorDisplay(t, operation_setting.RelayErrorDisplaySetting{Enabled: true, HideUpstreamErrors: true})
	lookups := 0
	previous := userLogLanguage
	userLogLanguage = func(userId int) string { lookups++; return "en" }
	t.Cleanup(func() { userLogLanguage = previous })

	logs := []*Log{upstreamErrorLog(), upstreamErrorLog(), streamFailedConsumeLog()}
	formatUserLogs(logs, 0)

	english := i18n.Translate(i18n.LangEn, i18n.MsgRelayErrorDefaultMessage)
	assert.Equal(t, english+" (request id: rid-1)", logs[0].Content)
	assert.Equal(t, english, streamStatusOf(t, logs[2])["end_error"])
	assert.Equal(t, 1, lookups)
}

// Switched off, nothing is checked and no language is looked up.
func TestFormatUserLogs_DisabledSkipsLanguageLookup(t *testing.T) {
	withLiveRelayErrorDisplay(t, operation_setting.RelayErrorDisplaySetting{Enabled: false, HideUpstreamErrors: true})
	previous := userLogLanguage
	userLogLanguage = func(userId int) string { t.Fatal("no lookup while disabled"); return "" }
	t.Cleanup(func() { userLogLanguage = previous })
	formatUserLogs([]*Log{upstreamErrorLog(), streamFailedConsumeLog()}, 0)
}

func TestPrivilegedLogViews_MaskOnlyMatchedErrorRules(t *testing.T) {
	previous := userLogLanguage
	userLogLanguage = func(int) string { return "en" }
	t.Cleanup(func() { userLogLanguage = previous })
	withLiveRelayErrorDisplay(t, operation_setting.RelayErrorDisplaySetting{
		Enabled: true, HideUpstreamErrors: true, DefaultMessage: "Fallback",
		Rules: `[
			{"groups":["vip"],"source":"any","keywords":["no available channel"],"action":"replace","message":"Model unavailable","status_code":503},
			{"source":"upstream","keywords":["context length"],"action":"keep"},
			{"source":"any","keywords":["secret"],"action":"edit","edits":[{"find":"secret","replace":"hidden"}]},
			{"source":"upstream","error_codes":["insufficient_quota"],"action":"replace","message":"Stream busy"}
		]`,
	})
	logs := []*Log{
		{Type: LogTypeError, UserId: 1, Group: "auto", RequestId: "rid-rule", Content: "No available channel for model gpt-6-luna under group private (request id: rid-rule)",
			Other: `{"error_type":"openai_error","error_code":"bad_response_status_code","status_code":500,"admin_info":{"use_channel":["7"],"relay_error_group":"vip"},"big":9007199254740993}`},
		{Type: LogTypeError, UserId: 1, RequestId: "rid-edit", Content: "upstream secret (request id: rid-edit)",
			Other: `{"error_type":"openai_error","error_code":"bad_response_status_code","status_code":500,"admin_info":{"use_channel":["7"]}}`},
		{Type: LogTypeError, UserId: 1, RequestId: "rid-keep", Content: "maximum context length exceeded (request id: rid-keep)",
			Other: `{"error_type":"openai_error","error_code":"bad_response_status_code","status_code":400}`},
		{Type: LogTypeError, UserId: 1, RequestId: "rid-fallback", Content: "unmatched upstream detail (request id: rid-fallback)",
			Other: `{"error_type":"openai_error","error_code":"bad_response_status_code","status_code":500}`},
		streamFailureLogWithInput(operation_setting.RelayStreamErrorCode, "insufficient_quota"),
		{Type: LogTypeConsume, UserId: 1, Content: "billing", Other: `{"model_ratio":1}`},
	}
	want := []string{
		"Model unavailable (request id: rid-rule)",
		"upstream hidden (request id: rid-edit)",
		"maximum context length exceeded (request id: rid-keep)",
		"unmatched upstream detail (request id: rid-fallback)",
		"Stream busy (request id: rid-sm)",
		"billing",
	}
	originals := []string{logs[0].Content, logs[1].Content, logs[2].Content, logs[3].Content, logs[4].Content, logs[5].Content}
	wantReplaced := map[int]string{0: want[0], 1: want[1], 4: want[4]}
	for _, index := range []int{0, 1, 4} {
		assert.Equal(t, want[index], MaskErrorLogContentForUser(logs[index], "en"), "the user view still receives the replacement")
	}

	formatters := []struct {
		name   string
		format func([]*Log)
	}{
		{name: "admin", format: FormatAdminLogs},
		{name: "root", format: FormatRootLogs},
		{name: "employee", format: formatEmployeeLogs},
	}
	for _, formatter := range formatters {
		t.Run(formatter.name, func(t *testing.T) {
			cloned := make([]*Log, len(logs))
			originalOther := make([]string, len(logs))
			for i, log := range logs {
				copyLog := *log
				cloned[i] = &copyLog
				originalOther[i] = log.Other
			}
			formatter.format(cloned)
			for i, log := range cloned {
				assert.Equal(t, originals[i], log.Content, "privileged views keep the original content")
				assert.Equal(t, wantReplaced[i], log.ReplacedContent, "replacement is attached only for explicit replace/edit matches")
				assert.Equal(t, originalOther[i], log.Other, "content presentation must not mask the original diagnostic metadata")
			}
		})
	}
}

func TestPrivilegedLogViews_TruncatedKeepStaysOriginal(t *testing.T) {
	lookups := make(map[int]int)
	previous := userLogLanguage
	userLogLanguage = func(userId int) string {
		lookups[userId]++
		return "en"
	}
	t.Cleanup(func() { userLogLanguage = previous })
	withLiveRelayErrorDisplay(t, operation_setting.RelayErrorDisplaySetting{
		Enabled: true, HideUpstreamErrors: true, DefaultMessage: "Fallback",
		Rules: `[
			{"source":"upstream","keywords":["context length"],"action":"keep"},
			{"source":"upstream","error_codes":["insufficient_quota"],"action":"replace","message":"Stream busy"},
			{"source":"any","keywords":["secret"],"action":"replace","message":"Hidden"}
		]`,
	})
	longKeep := "maximum context length exceeded " + strings.Repeat("a", operation_setting.MaxRelayErrorMatchLen)
	longKeepContent := longKeep + " (request id: rid-long)"
	longKeepOther := `{"error_type":"openai_error","error_code":"context_length_exceeded","status_code":400,"admin_info":{"use_channel":["7"]},"big":9007199254740993}`
	streamKeepContent := "stored stream original that must stay (request id: rid-stream-keep)"
	streamKeepOther := `{"error_code":"upstream_stream_error","admin_info":{"use_channel":["7"],"stream_error_code":"upstream_stream_error","stream_error_message":"context length exceeded","stream_error_truncated":true},"stream_result":{"failed":true,"settlement_state":"failed","usage_source":"none"},"big":9007199254740993}`
	longReplace := "secret " + strings.Repeat("b", operation_setting.MaxRelayErrorMatchLen)
	streamReplaceOther := `{"error_code":"upstream_stream_error","admin_info":{"use_channel":["7"],"stream_error_code":"insufficient_quota","stream_error_message":"quota low","stream_error_truncated":true},"stream_result":{"failed":true,"settlement_state":"failed","usage_source":"none"}}`
	logs := []*Log{
		{Type: LogTypeError, UserId: 1, RequestId: "rid-long", Content: longKeepContent, Other: longKeepOther},
		{Type: LogTypeError, UserId: 1, RequestId: "rid-stream-keep", Content: streamKeepContent, Other: streamKeepOther},
		{Type: LogTypeError, UserId: 2, RequestId: "rid-replace", Content: longReplace + " (request id: rid-replace)", Other: `{"error_type":"openai_error","error_code":"bad_response_status_code","status_code":500}`},
		{Type: LogTypeError, UserId: 2, RequestId: "rid-stream-replace", Content: "billing note (request id: rid-stream-replace)", Other: streamReplaceOther},
	}
	assert.NotEqual(t, longKeepContent, MaskErrorLogContentForUser(logs[0], "en"), "the user view still applies the length cap")
	assert.NotEqual(t, streamKeepContent, MaskErrorLogContentForUser(logs[1], "en"), "the user view still uses the recorded frame text")
	assert.Equal(t, longKeepContent, logs[0].Content)
	assert.Equal(t, streamKeepContent, logs[1].Content)

	want := []string{
		longKeepContent,
		streamKeepContent,
		"Hidden (request id: rid-replace)",
		"Stream busy (request id: rid-stream-replace)",
	}
	originals := []string{longKeepContent, streamKeepContent, logs[2].Content, logs[3].Content}
	wantReplaced := map[int]string{2: want[2], 3: want[3]}
	originalOther := []string{longKeepOther, streamKeepOther, logs[2].Other, streamReplaceOther}
	for _, formatter := range []struct {
		name   string
		format func([]*Log)
	}{
		{name: "admin", format: FormatAdminLogs},
		{name: "root", format: FormatRootLogs},
		{name: "employee", format: formatEmployeeLogs},
	} {
		t.Run(formatter.name, func(t *testing.T) {
			cloned := make([]*Log, len(logs))
			for i, log := range logs {
				copyLog := *log
				cloned[i] = &copyLog
			}
			formatter.format(cloned)
			for i, log := range cloned {
				assert.Equal(t, originals[i], log.Content)
				assert.Equal(t, wantReplaced[i], log.ReplacedContent)
				assert.Equal(t, originalOther[i], log.Other)
			}
		})
	}
	assert.Zero(t, lookups[1], "a truncated keep does not need the owner's language")
	assert.Equal(t, 3, lookups[2], "each privileged formatter looks the owner up once")
}

func TestPrivilegedLogViews_DisabledSkipsLanguageLookup(t *testing.T) {
	withLiveRelayErrorDisplay(t, operation_setting.RelayErrorDisplaySetting{
		Enabled: false,
		Rules:   `[{"source":"any","action":"replace","message":"Unavailable"}]`,
	})
	previous := userLogLanguage
	userLogLanguage = func(userId int) string { t.Fatal("no lookup while disabled"); return "" }
	t.Cleanup(func() { userLogLanguage = previous })
	for _, format := range []func([]*Log){FormatAdminLogs, FormatRootLogs, formatEmployeeLogs} {
		log := &Log{Type: LogTypeError, UserId: 1, Content: "original"}
		format([]*Log{log})
		assert.Equal(t, "original", log.Content)
		assert.Empty(t, log.ReplacedContent)
	}
}

func TestPrivilegedLogViews_EditFallbackUsesOwnerLanguageOncePerUser(t *testing.T) {
	require.NoError(t, i18n.Init())
	withLiveRelayErrorDisplay(t, operation_setting.RelayErrorDisplaySetting{
		Enabled: true,
		Rules:   `[{"source":"any","keywords":["secret"],"action":"edit","edits":[{"find":"secret","replace":""}]}]`,
	})
	languages := map[int]string{1: i18n.LangEn, 2: i18n.LangZhCN}
	lookups := make(map[int]int)
	previous := userLogLanguage
	userLogLanguage = func(userId int) string {
		lookups[userId]++
		return languages[userId]
	}
	t.Cleanup(func() { userLogLanguage = previous })

	logs := []*Log{
		{Type: LogTypeError, UserId: 1, RequestId: "rid-en", Content: "secret (request id: rid-en)"},
		{Type: LogTypeError, UserId: 2, RequestId: "rid-zh-1", Content: "secret (request id: rid-zh-1)"},
		{Type: LogTypeError, UserId: 2, RequestId: "rid-zh-2", Content: "secret (request id: rid-zh-2)"},
		{Type: LogTypeError, UserId: 3, RequestId: "rid-unmatched", Content: "unmatched (request id: rid-unmatched)"},
	}
	FormatAdminLogs(logs)

	english := i18n.Translate(i18n.LangEn, i18n.MsgRelayErrorDefaultMessage)
	chinese := i18n.Translate(i18n.LangZhCN, i18n.MsgRelayErrorDefaultMessage)
	assert.Equal(t, "secret (request id: rid-en)", logs[0].Content)
	assert.Equal(t, english+" (request id: rid-en)", logs[0].ReplacedContent)
	assert.Equal(t, "secret (request id: rid-zh-1)", logs[1].Content)
	assert.Equal(t, chinese+" (request id: rid-zh-1)", logs[1].ReplacedContent)
	assert.Equal(t, "secret (request id: rid-zh-2)", logs[2].Content)
	assert.Equal(t, chinese+" (request id: rid-zh-2)", logs[2].ReplacedContent)
	assert.Equal(t, "unmatched (request id: rid-unmatched)", logs[3].Content)
	assert.Empty(t, logs[3].ReplacedContent)
	assert.Equal(t, 1, lookups[1])
	assert.Equal(t, 1, lookups[2])
	assert.Zero(t, lookups[3], "an unmatched rule does not need the owner's language")
}

func TestLogViews_RedactNetworkErrorsAndPreserveRuleOrder(t *testing.T) {
	withLiveRelayErrorDisplay(t, operation_setting.RelayErrorDisplaySetting{
		Enabled: true,
		Rules:   `[{"source":"any","keywords":["i/o timeout"],"action":"replace","message":"Upstream timed out"}]`,
	})
	previousLang := userLogLanguage
	userLogLanguage = func(int) string { return i18n.LangEn }
	t.Cleanup(func() { userLogLanguage = previousLang })
	rawNetworkErr := `dial tcp 10.0.0.5:8080: i/o timeout (request id: rid-1)`
	unmatchedNetworkErr := `dial tcp 10.0.0.5:8080: connection refused (request id: rid-2)`

	employeeLogs := []*Log{
		{Type: LogTypeError, UserId: 1, RequestId: "rid-2", Content: unmatchedNetworkErr, Other: `{"stream_status":{"end_error":"dial tcp 10.0.0.5:8080: connection refused"}}`},
	}
	formatEmployeeLogs(employeeLogs)
	assert.Equal(t, common.NetworkErrorMessage, employeeLogs[0].Content)
	assert.Empty(t, employeeLogs[0].ReplacedContent)
	assert.NotContains(t, employeeLogs[0].Other, "10.0.0.5")
	assert.Contains(t, employeeLogs[0].Other, common.NetworkErrorMessage)

	adminLogs := []*Log{
		{Type: LogTypeError, UserId: 1, RequestId: "rid-1", Content: rawNetworkErr, Other: `{"error_type":"upstream_error"}`},
	}
	FormatAdminLogs(adminLogs)
	assert.Equal(t, common.NetworkErrorMessage, adminLogs[0].Content, "the original remains publicly redacted")
	assert.Equal(t, "Upstream timed out (request id: rid-1)", adminLogs[0].ReplacedContent)

	userLogs := []*Log{
		{Type: LogTypeError, UserId: 1, RequestId: "rid-1", Content: rawNetworkErr, Other: `{"error_type":"upstream_error"}`},
		{Type: LogTypeError, UserId: 1, RequestId: "rid-2", Content: unmatchedNetworkErr, Other: `{"error_type":"upstream_error","stream_status":{"end_error":"dial tcp 10.0.0.5:8080: connection refused"}}`},
	}
	formatUserLogs(userLogs, 0)
	assert.Equal(t, "Upstream timed out (request id: rid-1)", userLogs[0].Content, "rule matching must run before network redaction")
	assert.Equal(t, common.NetworkErrorMessage, userLogs[1].Content, "unmatched network error must still be redacted")
	assert.NotContains(t, userLogs[1].Other, "10.0.0.5")
}

func TestPrivilegedLogViews_ReplacedContentJSONOmitsEmpty(t *testing.T) {
	plain := &Log{Type: LogTypeError, Content: "original"}
	raw, err := common.Marshal(plain)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "replaced_content")

	replaced := &Log{Type: LogTypeError, Content: "original", ReplacedContent: "用户提示"}
	raw, err = common.Marshal(replaced)
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"content":"original"`)
	assert.Contains(t, string(raw), `"replaced_content":"用户提示"`)
}
