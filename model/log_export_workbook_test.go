package model

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/stretchr/testify/require"
	"github.com/xuri/excelize/v2"
)

func TestSummaryWorkbookLayout(t *testing.T) {
	acc := summaryAcc(t, LogSummaryDimensions(), 10)
	acc.quotaPerUnit = 1000
	for _, model := range []string{"=m*", "=M*", "=M*"} {
		require.NoError(t, acc.Add(&Log{CreatedAt: 1795046400, Username: "customer", Group: "group", ModelName: model, TokenName: "001", ChannelId: 2, PromptTokens: 5, CompletionTokens: 7, Quota: 125}))
	}
	path := filepath.Join(t.TempDir(), "report.xlsx")
	zh := func(key string) string { return i18n.Translate("zh-CN", key) }
	job := LogExportJob{Options: LogExportOptions{Header: true}}
	require.NoError(t, writeSummaryWorkbook(t.Context(), path, &job, acc, zh))
	f, err := excelize.OpenFile(path)
	require.NoError(t, err)
	defer f.Close()
	require.Equal(t, []string{"日期", "用户", "分组", "模型", "令牌", "渠道", "明细"}, f.GetSheetList())
	detail, err := f.GetRows("明细")
	require.NoError(t, err)
	require.Equal(t, []string{"日期", "分组", "模型", "令牌", "渠道 ID", "调用次数", "输入 Tokens", "输出 Tokens", "总 Tokens", "额度", "花费（美元）"}, detail[0])
	require.Equal(t, []string{"2026-11-19", "group", "=M*", "001", "2", "2", "10", "14", "24", "250", "0.250000"}, detail[1])
	formula, err := f.GetCellFormula("明细", "C2")
	require.NoError(t, err)
	require.Empty(t, formula)
	formula, err = f.GetCellFormula("模型", "B2")
	require.NoError(t, err)
	require.Contains(t, formula, "EXACT(")
	formula, err = f.GetCellFormula("用户", "B2")
	require.NoError(t, err)
	require.Equal(t, "SUM('明细'!$F$2:$F$3)", formula)
	models, err := f.GetRows("模型")
	require.NoError(t, err)
	require.Equal(t, []string{"合计", "3", "15", "21", "36", "375", "0.375000"}, models[3])
	for _, sheet := range []string{"模型", "明细"} {
		panes, err := f.GetPanes(sheet)
		require.NoError(t, err)
		require.Equal(t, "A2", panes.TopLeftCell)
	}
}

func TestSummaryWorkbookEmployeeAndLimits(t *testing.T) {
	en := func(key string) string { return i18n.Translate("en", key) }
	job := LogExportJob{EmployeeScope: &EmployeeExportScope{}}
	acc := summaryAcc(t, []string{"username", "model_name"}, 5)
	path := filepath.Join(t.TempDir(), "report.xlsx")
	require.NoError(t, writeSummaryWorkbook(t.Context(), path, &job, acc, en))
	f, err := excelize.OpenFile(path)
	require.NoError(t, err)
	empty, err := f.GetRows("User")
	require.NoError(t, err)
	require.Equal(t, [][]string{{"Total", "0", "0", "0", "0", "0.000000"}}, empty)
	require.NoError(t, f.Close())
	for _, name := range []string{"a", "A"} {
		require.NoError(t, acc.Add(&Log{Username: name, ModelName: "m", Quota: 250}))
	}
	require.NoError(t, writeSummaryWorkbook(t.Context(), path, &job, acc, en))
	rows := readSummaryDetails(t, path)
	require.Len(t, rows, 2)
	require.Equal(t, []string{"A", "m", "1", "0", "0", "0"}, rows[0][:6])
	require.Len(t, rows[0], 7) // Two dimensions, five visible metrics.
	require.Equal(t, "a", rows[1][0])
	require.NoError(t, os.Remove(path))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, writeSummaryWorkbook(ctx, path, &job, acc, en), context.Canceled)
	withLogExportSetting(t, func(s *operation_setting.LogExportSetting) { s.XlsxMaxRows = 1 })
	require.ErrorIs(t, writeSummaryWorkbook(t.Context(), path, &job, acc, en), ErrLogSummaryTooManyGroups)
	require.NoFileExists(t, path)
}
