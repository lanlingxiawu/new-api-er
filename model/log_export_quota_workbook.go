package model

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/xuri/excelize/v2"
)

type quotaSummaryWorkbook struct {
	file         *excelize.File
	styles       map[string]int
	header       bool
	includeQuota bool
	fields       []string
	userFields   []string
	userID       int
	username     string
	perUnit      float64
	translate    func(string) string
}

func quotaSummaryMetricKeys(includeQuota bool) []string {
	keys := []string{"request_count"}
	if includeQuota {
		keys = append(keys, "quota_usd")
	}
	return append(keys, "token_used", "cache_read_tokens", "cache_creation_tokens")
}

func quotaSummaryMetricValues(row quotaSummaryRow, perUnit float64, includeQuota bool) []any {
	values := []any{row.Calls}
	if includeQuota {
		usd := 0.0
		if perUnit != 0 {
			usd = float64(row.Quota) / perUnit
		}
		values = append(values, usd)
	}
	return append(values, row.TokenUsed, row.CacheRead, row.CacheCreation)
}

func quotaSummaryColumns(dim string) []string {
	switch dim {
	case QuotaSummaryDimTokenName:
		return []string{QuotaSummaryDimTokenName, "token_id"}
	case QuotaSummaryDimChannelName:
		return []string{QuotaSummaryDimChannelName, LogSummaryDimChannel}
	default:
		return []string{dim}
	}
}

func (b *quotaSummaryWorkbook) columns(dim string) []string {
	if b.fields == nil {
		return quotaSummaryColumns(dim)
	}
	columns := []string{}
	switch dim {
	case QuotaSummaryDimTokenName:
		if slices.Contains(b.fields, "token_name") {
			columns = append(columns, QuotaSummaryDimTokenName)
		}
		if slices.Contains(b.fields, "token_id") {
			columns = append(columns, "token_id")
		}
	case QuotaSummaryDimChannelName:
		if slices.Contains(b.fields, "channel_name") {
			columns = append(columns, QuotaSummaryDimChannelName)
		}
		if slices.Contains(b.fields, "channel_id") {
			columns = append(columns, LogSummaryDimChannel)
		}
	default:
		columns = append(columns, dim)
	}
	return columns
}

func (b *quotaSummaryWorkbook) cell(dim string, key quotaSummaryKey, reader *quotaExportReader, style int) excelize.Cell {
	var value any
	switch dim {
	case QuotaSummaryDimDate:
		parsed, _ := time.Parse(time.DateOnly, key.Date)
		value = parsed
	case "user_id":
		value = b.userID
	case "username_full":
		value = b.username
	case QuotaSummaryDimTokenName:
		value = reader.tokenNames[key.TokenID]
	case "token_id":
		value = key.TokenID
	case QuotaSummaryDimChannelName:
		value = reader.channelNames[key.ChannelID]
	case LogSummaryDimChannel:
		value = key.ChannelID
	case QuotaSummaryDimModel:
		value = key.Model
	}
	return excelize.Cell{Value: value, StyleID: style}
}

func quotaSummaryGroupedRows(rows map[quotaSummaryKey]*quotaSummaryRow, dims []string) (map[quotaSummaryKey]*quotaSummaryRow, error) {
	grouped := make(map[quotaSummaryKey]*quotaSummaryRow)
	for key, row := range rows {
		groupKey := quotaSummaryKey{}
		for _, dim := range dims {
			switch dim {
			case QuotaSummaryDimDate:
				groupKey.Date = key.Date
			case QuotaSummaryDimTokenName:
				groupKey.TokenID = key.TokenID
			case QuotaSummaryDimChannelName:
				groupKey.ChannelID = key.ChannelID
			case QuotaSummaryDimModel:
				groupKey.Model = key.Model
			}
		}
		current := grouped[groupKey]
		if current == nil {
			current = &quotaSummaryRow{}
			grouped[groupKey] = current
		}
		if err := current.accumulate(*row); err != nil {
			return nil, err
		}
	}
	return grouped, nil
}

func (b *quotaSummaryWorkbook) writeTable(ctx context.Context, sheet string, dims []string, rows map[quotaSummaryKey]*quotaSummaryRow, reader *quotaExportReader) error {
	stream, err := b.file.NewStreamWriter(sheet)
	if err != nil {
		return err
	}
	columns := make([]string, 0, len(dims)*2+2)
	for _, dim := range dims {
		columns = append(columns, b.columns(dim)...)
	}
	if len(b.userFields) > 0 {
		at := slices.Index(columns, QuotaSummaryDimDate) + 1
		columns = slices.Insert(columns, at, b.userFields...)
	}
	metrics := quotaSummaryMetricKeys(b.includeQuota)
	for i, key := range append(slices.Clone(columns), metrics...) {
		width := 18.0
		if key == QuotaSummaryDimModel || key == QuotaSummaryDimTokenName || key == QuotaSummaryDimChannelName {
			width = 28
		}
		if err := stream.SetColWidth(i+1, i+1, width); err != nil {
			return err
		}
	}
	first := 1
	if b.header {
		header := make([]any, 0, len(columns)+len(metrics))
		for _, key := range columns {
			header = append(header, excelize.Cell{StyleID: b.styles["header"], Value: b.translate(logSummaryDimI18nKey(key))})
		}
		for _, key := range metrics {
			header = append(header, excelize.Cell{StyleID: b.styles["header"], Value: b.translate(logSummaryMetricI18nKey(key))})
		}
		if err := stream.SetPanes(&excelize.Panes{Freeze: true, YSplit: 1, TopLeftCell: "A2", ActivePane: "bottomLeft"}); err != nil {
			return err
		}
		if err := stream.SetRow("A1", header, excelize.RowOpts{Height: 24}); err != nil {
			return err
		}
		first = 2
	}
	keys := slices.Collect(maps.Keys(rows))
	sort.Slice(keys, func(i, j int) bool { return quotaSummaryKeyLess(keys[i], keys[j]) })
	grand := quotaSummaryRow{}
	for i, key := range keys {
		if err := ctx.Err(); err != nil {
			return err
		}
		row := rows[key]
		if err := grand.accumulate(*row); err != nil {
			return err
		}
		cells := make([]any, 0, len(columns)+len(metrics))
		for _, dim := range columns {
			style := b.styles["text"]
			if dim == QuotaSummaryDimDate {
				style = b.styles["date"]
			}
			cells = append(cells, b.cell(dim, key, reader, style))
		}
		for j, value := range quotaSummaryMetricValues(*row, b.perUnit, b.includeQuota) {
			style := b.styles["int"]
			if metrics[j] == "quota_usd" {
				style = b.styles["usd"]
			}
			cells = append(cells, excelize.Cell{Value: value, StyleID: style})
		}
		if err := stream.SetRow("A"+strconv.Itoa(first+i), cells, excelize.RowOpts{Height: 18}); err != nil {
			return err
		}
	}
	cells := make([]any, 0, len(columns)+len(metrics))
	if len(columns) > 0 {
		cells = append(cells, excelize.Cell{Value: b.translate(i18n.MsgLogExportSummaryTotal), StyleID: b.styles["total"]})
		for range len(columns) - 1 {
			cells = append(cells, excelize.Cell{StyleID: b.styles["total"]})
		}
	}
	for j, value := range quotaSummaryMetricValues(grand, b.perUnit, b.includeQuota) {
		style := b.styles["total_int"]
		if metrics[j] == "quota_usd" {
			style = b.styles["total_usd"]
		}
		cells = append(cells, excelize.Cell{Value: value, StyleID: style})
	}
	if err := stream.SetRow("A"+strconv.Itoa(first+len(keys)), cells, excelize.RowOpts{Height: 18}); err != nil {
		return err
	}
	if b.header {
		lastColumn, err := excelize.ColumnNumberToName(len(columns) + len(metrics))
		if err != nil {
			return err
		}
		lastRow := max(first+len(keys)-1, 1)
		if err := b.file.AutoFilter(sheet, fmt.Sprintf("A1:%s%d", lastColumn, lastRow), nil); err != nil {
			return err
		}
	}
	return stream.Flush()
}

func writeQuotaSummaryWorkbook(ctx context.Context, path string, job *LogExportJob, acc *quotaSummaryAccumulator, reader *quotaExportReader) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	if acc.Groups() > operation_setting.GetLogExportSetting().GetXlsxMaxRows() {
		return ErrLogSummaryTooManyGroups
	}
	file := excelize.NewFile()
	styler := summaryWorkbook{file: file, fontFamily: "宋体", fontSize: 11}
	if err := styler.createStyles(); err != nil {
		_ = file.Close()
		return err
	}
	var userFields []string
	if acc.userKnown && acc.singleUser && (acc.userID != 0 || acc.username != "") {
		if job.EmployeeScope == nil {
			userFields = []string{"user_id", "username_full"}
		} else {
			if slices.Contains(job.Columns, "user_id") {
				userFields = append(userFields, "user_id")
			}
			if slices.Contains(job.Columns, "username") {
				userFields = append(userFields, "username_full")
			}
		}
	}
	var fields []string
	if job.EmployeeScope != nil {
		fields = job.Columns
	}
	book := quotaSummaryWorkbook{
		file: file, styles: styler.styles, header: job.Options.Header,
		includeQuota: job.EmployeeScope == nil || slices.Contains(job.Columns, "quota"),
		fields:       fields, userFields: userFields,
		userID: acc.userID, username: acc.username,
		perUnit: reader.perUnit, translate: func(key string) string { return i18n.Translate(job.Lang, key) },
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	type summaryTable struct {
		name string
		dims []string
		rows map[quotaSummaryKey]*quotaSummaryRow
	}
	tables := make([]summaryTable, 0, len(acc.dims)+2)
	for _, dim := range acc.dims {
		rows, err := quotaSummaryGroupedRows(acc.rows, []string{dim})
		if err != nil {
			return err
		}
		tables = append(tables, summaryTable{
			name: book.translate("log_export.summary.quota_sheet." + dim), dims: []string{dim}, rows: rows,
		})
		if dim == QuotaSummaryDimDate && slices.Contains(acc.dims, QuotaSummaryDimModel) {
			rows, err := quotaSummaryGroupedRows(acc.rows, []string{QuotaSummaryDimDate, QuotaSummaryDimModel})
			if err != nil {
				return err
			}
			tables = append(tables, summaryTable{
				name: book.translate(i18n.MsgLogExportSummaryQuotaSheetDateModel),
				dims: []string{QuotaSummaryDimDate, QuotaSummaryDimModel}, rows: rows,
			})
		}
	}
	for i, table := range tables {
		if i == 0 {
			if err := file.SetSheetName("Sheet1", table.name); err != nil {
				return err
			}
		} else if _, err := file.NewSheet(table.name); err != nil {
			return err
		}
		if err := book.writeTable(ctx, table.name, table.dims, table.rows, reader); err != nil {
			return err
		}
	}
	details := book.translate(i18n.MsgLogExportSummaryDetails)
	if _, err := file.NewSheet(details); err != nil {
		return err
	}
	if err := book.writeTable(ctx, details, acc.dims, acc.rows, reader); err != nil {
		return err
	}
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	file.SetZipWriter(func(w io.Writer) excelize.ZipWriter { return zip.NewWriter(summaryArchiveWriter{ctx, out}) })
	if err := file.Write(io.Discard); err != nil {
		return err
	}
	return ctx.Err()
}

func appendQuotaExportSummaryPart(ctx context.Context, job *LogExportJob, acc *quotaSummaryAccumulator, reader *quotaExportReader) error {
	if err := CheckLogExportDiskSpace(); err != nil {
		return err
	}
	index := len(job.Parts) + 1
	path := LogExportSummaryPartFilePath(job.JobID, index, LogExportFormatXlsx)
	if err := writeQuotaSummaryWorkbook(ctx, path, job, acc, reader); err != nil {
		_ = os.Remove(path)
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		_ = os.Remove(path)
		return err
	}
	job.BytesOut += info.Size()
	job.Parts = append(job.Parts, LogExportPart{
		Index: index, Kind: LogExportPartKindSummary, Format: LogExportFormatXlsx,
		Path: path, Rows: int64(acc.Groups()), Bytes: info.Size(),
		StartTime: job.Filters.StartTimestamp, EndTime: job.Filters.EndTimestamp,
	})
	return nil
}
