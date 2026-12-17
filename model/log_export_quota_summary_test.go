package model

import (
	"archive/zip"
	"context"
	"io"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/stretchr/testify/require"
	"github.com/xuri/excelize/v2"
)

func TestNormalizeQuotaSummaryDimensions(t *testing.T) {
	dims, err := NormalizeQuotaSummaryDimensions([]string{"model_name", "date", "channel_name", "token_name"})
	require.NoError(t, err)
	require.Equal(t, QuotaSummaryDimensions(), dims)
	_, err = NormalizeQuotaSummaryDimensions(nil)
	require.ErrorIs(t, err, ErrLogSummaryNoDimensions)
	_, err = NormalizeQuotaSummaryDimensions([]string{"hour"})
	require.ErrorIs(t, err, ErrLogSummaryUnknownDimension)
	_, err = NormalizeQuotaSummaryDimensions([]string{"date", "date"})
	require.ErrorIs(t, err, ErrLogSummaryUnknownDimension)
}

func TestQuotaSummaryAccumulatorAggregatesMetricsAndDate(t *testing.T) {
	acc, err := newQuotaSummaryAccumulator(QuotaSummaryDimensions(), time.UTC, 10)
	require.NoError(t, err)
	day := time.Date(2026, 9, 18, 23, 30, 0, 0, time.UTC).Unix()
	for _, row := range []QuotaData{
		{CreatedAt: day, TokenID: 7, ChannelID: 9, ModelName: "gpt", Count: 2, TokenUsed: 10, CacheReadTokens: 3, CacheCreationTokens: 4, Quota: 200},
		{CreatedAt: day, TokenID: 7, ChannelID: 9, ModelName: "gpt", Count: 3, TokenUsed: 1, CacheReadTokens: 2, CacheCreationTokens: 1, Quota: 300},
		{CreatedAt: day + 3600, TokenID: 7, ChannelID: 9, ModelName: "gpt", Count: 1, TokenUsed: 5, Quota: 50},
	} {
		require.NoError(t, acc.Add(&row))
	}
	require.Equal(t, 2, acc.Groups())
	require.Equal(t, &quotaSummaryRow{Calls: 5, TokenUsed: 11, CacheRead: 5, CacheCreation: 5, Quota: 500}, acc.rows[quotaSummaryKey{Date: "2026-09-18", TokenID: 7, ChannelID: 9, Model: "gpt"}])

	shanghai, err := newQuotaSummaryAccumulator([]string{QuotaSummaryDimDate}, time.FixedZone("UTC+8", 8*3600), 10)
	require.NoError(t, err)
	require.NoError(t, shanghai.Add(&QuotaData{CreatedAt: day}))
	require.Contains(t, shanghai.rows, quotaSummaryKey{Date: "2026-09-19"})
}

func TestQuotaSummaryAccumulatorGroupLimit(t *testing.T) {
	acc, err := newQuotaSummaryAccumulator([]string{QuotaSummaryDimModel}, time.UTC, 2)
	require.NoError(t, err)
	require.NoError(t, acc.Add(&QuotaData{ModelName: "a"}))
	require.NoError(t, acc.Add(&QuotaData{ModelName: "b"}))
	require.NoError(t, acc.Add(&QuotaData{ModelName: "a", Count: 2}))
	require.ErrorIs(t, acc.Add(&QuotaData{ModelName: "c"}), ErrLogSummaryTooManyGroups)
}

func TestQuotaSummaryWorkbookUsesNamesAndStableIDs(t *testing.T) {
	acc, err := newQuotaSummaryAccumulator(QuotaSummaryDimensions(), time.UTC, 10)
	require.NoError(t, err)
	at := time.Date(2026, 9, 18, 10, 0, 0, 0, time.UTC).Unix()
	for _, row := range []QuotaData{
		{CreatedAt: at, UserID: 1930, Username: "hehan", TokenID: 7, ChannelID: 9, ModelName: "gpt", Count: 2, TokenUsed: 10, CacheReadTokens: 3, CacheCreationTokens: 4, Quota: 200},
		{CreatedAt: at, UserID: 1930, Username: "hehan", TokenID: 7, ChannelID: 9, ModelName: "gpt", Count: 3, TokenUsed: 1, CacheReadTokens: 2, CacheCreationTokens: 1, Quota: 300},
		{CreatedAt: at, UserID: 1930, Username: "hehan", TokenID: 8, ChannelID: 9, ModelName: "gpt", Count: 1, TokenUsed: 5, Quota: 50},
	} {
		require.NoError(t, acc.Add(&row))
	}
	reader := &quotaExportReader{
		perUnit:      500000,
		tokenNames:   map[int]string{7: "Same key", 8: "Same key"},
		channelNames: map[int]string{9: "Main channel"},
	}
	job := &LogExportJob{Lang: "zh-CN", Columns: []string{"quota"}, Options: LogExportOptions{Header: true}}
	path := filepath.Join(t.TempDir(), "quota-summary.xlsx")
	require.NoError(t, writeQuotaSummaryWorkbook(context.Background(), path, job, acc, reader))
	book, err := excelize.OpenFile(path)
	require.NoError(t, err)
	defer book.Close()
	require.Equal(t, []string{"按日汇总", "按日模型汇总", "按Key ID汇总", "按渠道汇总", "按模型汇总", "明细"}, book.GetSheetList())
	rows, err := book.GetRows("明细")
	require.NoError(t, err)
	require.Equal(t, []string{"日期", "用户 ID", "用户名", "令牌", "令牌 ID", "渠道", "渠道 ID", "模型", "请求次数", "消耗额度（美元）", "消耗 Token", "缓存读取 Token", "缓存创建 Token"}, rows[0])
	require.Equal(t, []string{"2026-09-18", "1930", "hehan", "Same key", "7", "Main channel", "9", "gpt", "5", "0.001000", "11", "5", "5"}, rows[1])
	require.Equal(t, []string{"2026-09-18", "1930", "hehan", "Same key", "8", "Main channel", "9", "gpt", "1", "0.000100", "5", "0", "0"}, rows[2])
	tokens, err := book.GetRows("按Key ID汇总")
	require.NoError(t, err)
	require.Len(t, tokens, 4)
	require.Equal(t, []string{"1930", "hehan", "Same key", "7", "5", "0.001000", "11", "5", "5"}, tokens[1])
	require.Equal(t, []string{"1930", "hehan", "Same key", "8", "1", "0.000100", "5", "0", "0"}, tokens[2])
	styleID, err := book.GetCellStyle("明细", "A1")
	require.NoError(t, err)
	style, err := book.GetStyle(styleID)
	require.NoError(t, err)
	require.Equal(t, "宋体", style.Font.Family)
	require.Equal(t, 11.0, style.Font.Size)
	require.True(t, style.Font.Bold)
	archive, err := zip.OpenReader(path)
	require.NoError(t, err)
	defer archive.Close()
	foundFilter := false
	for _, file := range archive.File {
		if file.Name != "xl/worksheets/sheet1.xml" {
			continue
		}
		reader, err := file.Open()
		require.NoError(t, err)
		content, err := io.ReadAll(reader)
		require.NoError(t, err)
		require.NoError(t, reader.Close())
		require.Contains(t, string(content), "<autoFilter")
		foundFilter = true
	}
	require.True(t, foundFilter)
}

func TestQuotaExportTokenNameQueryFailureDoesNotPoisonCache(t *testing.T) {
	requireDB(t)
	user := mkUser(t, nil)
	token := mkToken(t, user.Id, func(token *Token) { token.Name = "summary-key" })
	reader := &quotaExportReader{tokenNames: map[int]string{0: ""}, needTokenName: true}
	rows := []QuotaData{{TokenID: token.Id}}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, reader.resolveTokenNames(cancelled, rows), context.Canceled)
	require.NoError(t, reader.resolveTokenNames(context.Background(), rows))
	require.Equal(t, "summary-key", reader.tokenNames[token.Id])
}

func TestQuotaSummaryWorkbookEmployeeCanHideQuota(t *testing.T) {
	acc, err := newQuotaSummaryAccumulator([]string{QuotaSummaryDimModel}, time.UTC, 10)
	require.NoError(t, err)
	require.NoError(t, acc.Add(&QuotaData{ModelName: "gpt", Count: 2, Quota: 500000}))
	job := &LogExportJob{Lang: "en", EmployeeScope: &EmployeeExportScope{}, Options: LogExportOptions{Header: true}}
	path := filepath.Join(t.TempDir(), "quota-summary.xlsx")
	require.NoError(t, writeQuotaSummaryWorkbook(context.Background(), path, job, acc, &quotaExportReader{perUnit: common.QuotaPerUnit}))
	book, err := excelize.OpenFile(path)
	require.NoError(t, err)
	defer book.Close()
	rows, err := book.GetRows("Details")
	require.NoError(t, err)
	require.Equal(t, []string{"Model", "Requests", "Tokens Used", "Cache Read Tokens", "Cache Creation Tokens"}, rows[0])
}

func TestQuotaSummaryEmployeeFieldsControlVisibleColumns(t *testing.T) {
	for _, tc := range []struct {
		name    string
		dim     string
		columns []string
		header  string
	}{
		{"channel ID only", QuotaSummaryDimChannelName, []string{"channel_id", "quota"}, "Channel ID"},
		{"channel name only", QuotaSummaryDimChannelName, []string{"channel_name", "quota"}, "Channel"},
		{"key name only", QuotaSummaryDimTokenName, []string{"token_name", "quota"}, "Token"},
		{"model without user fields", QuotaSummaryDimModel, []string{"model_name", "quota"}, "Model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			acc, err := newQuotaSummaryAccumulator([]string{tc.dim}, time.UTC, 10)
			require.NoError(t, err)
			require.NoError(t, acc.Add(&QuotaData{UserID: 42, Username: "customer", TokenID: 7, ChannelID: 9, ModelName: "gpt", Count: 2, Quota: 500000}))
			job := &LogExportJob{Lang: "en", EmployeeScope: &EmployeeExportScope{}, Columns: tc.columns, SummaryDims: []string{tc.dim}, Options: LogExportOptions{Header: true}}
			reader, err := newQuotaExportReader(job)
			require.NoError(t, err)
			reader.tokenNames = map[int]string{7: "secret-key-name"}
			reader.channelNames = map[int]string{9: "secret-channel-name"}
			require.Equal(t, slices.Contains(tc.columns, "token_name"), reader.needTokenName)
			require.Equal(t, slices.Contains(tc.columns, "channel_name"), reader.needChannelName)
			path := filepath.Join(t.TempDir(), "quota-summary.xlsx")
			require.NoError(t, writeQuotaSummaryWorkbook(context.Background(), path, job, acc, reader))
			book, err := excelize.OpenFile(path)
			require.NoError(t, err)
			rows, err := book.GetRows("Details")
			require.NoError(t, err)
			require.NoError(t, book.Close())
			require.Equal(t, tc.header, rows[0][0])
			require.NotContains(t, rows[0], "User ID")
			require.NotContains(t, rows[0], "Username")
			if tc.header == "Channel ID" {
				require.NotContains(t, rows[0], "Channel")
			}
			if tc.header == "Channel" {
				require.NotContains(t, rows[0], "Channel ID")
			}
			if tc.header == "Token" {
				require.NotContains(t, rows[0], "Token ID")
			}
		})
	}
}

func TestQuotaExportEmployeeChannelIDOnlyEndToEnd(t *testing.T) {
	requireDB(t)
	enableRedis(t)
	fastExportSettings(t, func(s *operation_setting.LogExportSetting) { s.EmployeeExportEnabled = true })
	employee, customer, _ := employeeExportFixture(t)
	channel := mkChannel(t, func(channel *Channel) { channel.Name = "confidential-channel-name" })
	tpl := &EmployeeExportTemplate{
		Name: uniq("employee-channel-id-only"), DataSource: LogExportDataQuota, Enabled: true,
		Columns: []string{"username", "channel_id", "quota"}, Format: LogExportFormatXlsx,
		Mode: LogExportModeSummary, SummaryDims: []string{QuotaSummaryDimChannelName},
		AllowedFilters: []string{"channel_id"}, Options: LogExportOptions{Header: true, Timezone: "UTC"},
	}
	require.NoError(t, SaveEmployeeExportTemplate(context.Background(), tpl, employee.Id))
	t.Cleanup(func() { DB.Delete(&EmployeeExportTemplate{}, tpl.Id) })
	at := usedataUniqTime()
	mkQuotaData(t, func(row *QuotaData) {
		row.UserID, row.Username, row.CreatedAt = customer.Id, customer.Username, at
		row.ChannelID, row.Count, row.Quota = channel.Id, 2, 500000
		row.TokenUsed = 0
	})
	job := quotaExportJob(employee, at, at, &QuotaExportFilter{ChannelID: &channel.Id})
	job.Columns, job.Format, job.Mode, job.SummaryDims = tpl.Columns, tpl.Format, tpl.Mode, tpl.SummaryDims
	job.EmployeeScope = &EmployeeExportScope{TemplateKey: tpl.Key, TemplateName: tpl.Name, TemplateVersion: tpl.Version, CustomerIDs: []int{customer.Id}}
	require.NoError(t, runExportJob(t, job))
	require.Len(t, job.Parts, 1)
	book, err := excelize.OpenFile(job.Parts[0].Path)
	require.NoError(t, err)
	rows, err := book.GetRows("明细")
	require.NoError(t, err)
	require.NoError(t, book.Close())
	require.Equal(t, []string{"用户名", "渠道 ID", "请求次数", "消耗额度（美元）", "消耗 Token", "缓存读取 Token", "缓存创建 Token"}, rows[0])
	require.Equal(t, []string{customer.Username, strconv.Itoa(channel.Id), "2", "1.000000", "0", "0", "0"}, rows[1])
	require.NotContains(t, rows[0], "渠道")
	require.NotContains(t, rows[0], "渠道名称")
}

func TestQuotaExportSummaryAndBothEndToEnd(t *testing.T) {
	requireDB(t)
	enableRedis(t)
	fastExportSettings(t, nil)
	user := mkUser(t, func(user *User) { user.Role = common.RoleAdminUser })
	token := mkToken(t, user.Id, func(token *Token) { token.Name = "summary-key" })
	channel := mkChannel(t, func(channel *Channel) { channel.Name = "summary-channel" })
	at := usedataUniqTime()
	username := uniq("quota-summary")
	for _, row := range []QuotaData{
		{Count: 2, TokenUsed: 10, CacheReadTokens: 3, CacheCreationTokens: 4, Quota: 250000},
		{Count: 3, TokenUsed: 5, CacheReadTokens: 2, CacheCreationTokens: 1, Quota: 250000},
	} {
		mkQuotaData(t, func(data *QuotaData) {
			*data = row
			data.UserID, data.Username, data.CreatedAt = user.Id, username, at
			data.TokenID, data.ChannelID, data.ModelName = token.Id, channel.Id, "gpt-summary"
		})
	}
	for _, mode := range []string{LogExportModeSummary, LogExportModeBoth} {
		t.Run(mode, func(t *testing.T) {
			job := quotaExportJob(user, at, at, &QuotaExportFilter{Username: username})
			job.Mode = mode
			job.SummaryDims = QuotaSummaryDimensions()
			require.NoError(t, runExportJob(t, job))
			summary := job.Parts[len(job.Parts)-1]
			require.Equal(t, LogExportPartKindSummary, summary.Kind)
			require.Equal(t, LogExportFormatXlsx, summary.Format)
			require.EqualValues(t, 1, summary.Rows)
			book, err := excelize.OpenFile(summary.Path)
			require.NoError(t, err)
			rows, err := book.GetRows("明细")
			require.NoError(t, err)
			require.NoError(t, book.Close())
			require.Equal(t, []string{time.Unix(at, 0).UTC().Format(time.DateOnly), strconv.Itoa(user.Id), username, "summary-key", strconv.Itoa(token.Id), "summary-channel", strconv.Itoa(channel.Id), "gpt-summary", "5", "1.000000", "15", "5", "5"}, rows[1])
			if mode == LogExportModeSummary {
				require.Equal(t, LogExportFormatXlsx, job.Format)
				require.Len(t, job.Parts, 1)
				require.EqualValues(t, 1, job.RowCount)
			} else {
				require.Len(t, job.Parts, 2)
				require.EqualValues(t, 2, job.RowCount)
				detail, _ := readCSVGz(t, job.Parts[0].Path)
				require.Len(t, detail, 3)
			}
		})
	}
}
