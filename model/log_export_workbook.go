package model

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/xuri/excelize/v2"
)

// Use the same column order and widths on every tab.
var summaryColumnWidths = map[string]float64{
	"date": 16.88, "username": 15.63, "group": 25.63, "model_name": 32.5,
	"token_name": 23.25, "channel": 12.5, "calls": 14, "prompt_tokens": 20.75,
	"completion_tokens": 19.38, "total_tokens": 20.75, "quota": 21.5, "cost_usd": 19.75,
}

type summaryWorkbook struct {
	file         *excelize.File
	translate    func(string) string
	header       bool
	styles       map[string]int
	details      string
	metrics      []string
	quotaPerUnit float64
	fontFamily   string
	fontSize     float64
}

func writeSummaryWorkbook(ctx context.Context, path string, job *LogExportJob, acc *logSummaryAccumulator, translate func(string) string) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	if acc.Groups() > operation_setting.GetLogExportSetting().GetXlsxMaxRows() {
		return ErrLogSummaryTooManyGroups
	}
	dims := NormalizeLogSummaryDimensions(acc.dims, job.EmployeeScope == nil)
	if len(dims) != len(acc.dims) {
		return ErrLogSummaryUnknownDimension
	}
	book := summaryWorkbook{file: excelize.NewFile(), translate: translate, header: job.Options.Header,
		details: translate(i18n.MsgLogExportSummaryDetails), metrics: logSummaryMetrics, quotaPerUnit: acc.quotaPerUnit}
	defer func() { err = errors.Join(err, book.file.Close()) }()
	if book.quotaPerUnit <= 0 {
		book.quotaPerUnit = common.QuotaPerUnit
	}
	if job.EmployeeScope != nil && !slices.Contains(job.Columns, "quota") {
		book.metrics = slices.DeleteFunc(slices.Clone(book.metrics), func(m string) bool { return m == "quota" })
	}
	if err := book.createStyles(); err != nil {
		return err
	}
	keys := slices.Collect(maps.Keys(acc.rows))
	sort.Slice(keys, func(i, j int) bool { return summaryKeyLess(keys[i], keys[j]) })
	detailDims := slices.Clone(dims)
	if len(keys) > 0 && slices.Contains(dims, LogSummaryDimUsername) && !slices.ContainsFunc(keys, func(k logSummaryKey) bool { return k.Username != keys[0].Username }) {
		detailDims = slices.DeleteFunc(detailDims, func(d string) bool { return d == LogSummaryDimUsername })
	}
	for i, dim := range dims {
		name := translate(logSummaryDimI18nKey(dim))
		if dim == LogSummaryDimChannel {
			name = translate(i18n.MsgLogExportSummaryChannelSheet)
		}
		if i == 0 {
			err = book.file.SetSheetName("Sheet1", name)
		} else {
			_, err = book.file.NewSheet(name)
		}
		if err != nil {
			return err
		}
		if err := book.writeDimension(ctx, name, dim, detailDims, keys, acc.rows); err != nil {
			return err
		}
	}
	if _, err := book.file.NewSheet(book.details); err != nil {
		return err
	}
	stream, first, err := book.startSheet(book.details, detailDims, true)
	if err != nil {
		return err
	}
	for i, key := range keys {
		if err := ctx.Err(); err != nil {
			return err
		}
		cells := make([]any, 0, len(detailDims)+len(book.metrics))
		for _, dim := range detailDims {
			cells = append(cells, book.dimensionCell(dim, summaryDimValue(key, dim)))
		}
		values, err := book.metricValues(*acc.rows[key])
		if err != nil {
			return err
		}
		for j, value := range values {
			cells = append(cells, excelize.Cell{Value: value, StyleID: book.metricStyle(j, false)})
		}
		if err := stream.SetRow("A"+strconv.Itoa(first+i), cells, excelize.RowOpts{Height: 18}); err != nil {
			return err
		}
	}
	if err := stream.Flush(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	// Excelize otherwise buffers the whole ZIP in WriteToBuffer before copying it out.
	book.file.SetZipWriter(func(io.Writer) excelize.ZipWriter { return zip.NewWriter(summaryArchiveWriter{ctx, out}) })
	if err := book.file.Write(io.Discard); err != nil {
		return err
	}
	return ctx.Err()
}

type summaryArchiveWriter struct {
	ctx context.Context
	out io.Writer
}

func (w summaryArchiveWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	return w.out.Write(p)
}

func (b *summaryWorkbook) createStyles() error {
	b.styles = make(map[string]int)
	fontFamily := b.fontFamily
	if fontFamily == "" {
		fontFamily = "Microsoft YaHei"
	}
	fontSize := b.fontSize
	if fontSize == 0 {
		fontSize = 10
	}
	for _, name := range []string{"text", "header", "total", "int", "date", "usd", "total_int", "total_usd", "total_date"} {
		style := excelize.Style{
			Font:      &excelize.Font{Family: fontFamily, Size: fontSize, Bold: name == "header" || strings.HasPrefix(name, "total")},
			Alignment: &excelize.Alignment{Vertical: "center"},
		}
		format := ""
		switch name {
		case "header":
			style.Alignment.Horizontal = "center"
		case "date", "total_date":
			format = "yyyy-mm-dd"
		case "int", "total_int":
			format = "#,##0"
		case "usd", "total_usd":
			format = "#,##0.000000"
		}
		if format != "" {
			style.CustomNumFmt = &format
		}
		id, err := b.file.NewStyle(&style)
		if err != nil {
			return err
		}
		b.styles[name] = id
	}
	return nil
}

func (b *summaryWorkbook) startSheet(name string, dims []string, freeze bool) (*excelize.StreamWriter, int, error) {
	sw, err := b.file.NewStreamWriter(name)
	if err != nil {
		return nil, 0, err
	}
	header := make([]any, 0, len(dims)+len(b.metrics))
	for i, key := range append(slices.Clone(dims), b.metrics...) {
		width := summaryColumnWidths[key]
		if name == b.details && key == "date" {
			width = 16.25
		}
		if name == b.details && key == "channel" {
			width = 11
		}
		if err := sw.SetColWidth(i+1, i+1, width); err != nil {
			return nil, 0, err
		}
		label := logSummaryMetricI18nKey(key)
		if i < len(dims) {
			label = logSummaryDimI18nKey(key)
		}
		header = append(header, excelize.Cell{StyleID: b.styles["header"], Value: b.translate(label)})
	}
	if !b.header {
		return sw, 1, nil
	}
	if freeze {
		if err := sw.SetPanes(&excelize.Panes{Freeze: true, YSplit: 1, TopLeftCell: "A2", ActivePane: "bottomLeft"}); err != nil {
			return nil, 0, err
		}
	}
	return sw, 2, sw.SetRow("A1", header, excelize.RowOpts{Height: 24})
}

func (b *summaryWorkbook) dimensionCell(dim, value string) excelize.Cell {
	if dim == "date" {
		date, _ := time.Parse(time.DateOnly, value)
		return excelize.Cell{Value: date, StyleID: b.styles["date"]}
	}
	if dim == "channel" && value != "" {
		id, _ := strconv.Atoi(value)
		return excelize.Cell{Value: id, StyleID: b.styles["text"]}
	}
	return excelize.Cell{Value: value, StyleID: b.styles["text"]}
}

func (b *summaryWorkbook) metricStyle(index int, total bool) int {
	name := "int"
	if b.metrics[index] == "cost_usd" {
		name = "usd"
	}
	if total {
		name = "total_" + name
	}
	return b.styles[name]
}

func summaryAdd(x, y int64) (int64, error) {
	if (y > 0 && x > math.MaxInt64-y) || (y < 0 && x < math.MinInt64-y) {
		return 0, ErrLogExportReprice
	}
	return x + y, nil
}

func (r *logSummaryRow) accumulate(row logSummaryRow) (err error) {
	if r.Calls, err = summaryAdd(r.Calls, row.Calls); err != nil {
		return err
	}
	if r.PromptTokens, err = summaryAdd(r.PromptTokens, row.PromptTokens); err != nil {
		return err
	}
	if r.CompletionTokens, err = summaryAdd(r.CompletionTokens, row.CompletionTokens); err != nil {
		return err
	}
	r.Quota, err = summaryAdd(r.Quota, row.Quota)
	return err
}

func (b *summaryWorkbook) metricValues(row logSummaryRow) ([]any, error) {
	total, err := summaryAdd(row.PromptTokens, row.CompletionTokens)
	if err != nil {
		return nil, err
	}
	values := []any{row.Calls, row.PromptTokens, row.CompletionTokens, total}
	if slices.Contains(b.metrics, "quota") {
		values = append(values, row.Quota)
	}
	var usd float64
	if b.quotaPerUnit != 0 {
		usd = float64(row.Quota) / b.quotaPerUnit
	}
	return append(values, usd), nil
}

func (b *summaryWorkbook) writeDimension(ctx context.Context, name, dim string, detailDims []string, keys []logSummaryKey, rows map[logSummaryKey]*logSummaryRow) error {
	stream, first, err := b.startSheet(name, []string{dim}, dim == "model_name")
	if err != nil {
		return err
	}
	totals := map[string]*logSummaryRow{}
	var labels []string
	var grand logSummaryRow
	for _, key := range keys {
		if err := ctx.Err(); err != nil {
			return err
		}
		value := summaryDimValue(key, dim)
		if totals[value] == nil {
			labels = append(labels, value)
			totals[value] = &logSummaryRow{}
		}
		if err := totals[value].accumulate(*rows[key]); err != nil {
			return err
		}
	}
	// Text labels follow their first occurrence in the sorted combination rows.
	if dim == "channel" {
		sort.Slice(labels, func(i, j int) bool {
			a, _ := strconv.Atoi(labels[i])
			b, _ := strconv.Atoi(labels[j])
			return a < b
		})
	}
	detailEnd := first + len(keys) - 1
	ranges := make([]string, len(detailDims)+len(b.metrics))
	for i := range ranges {
		col, _ := excelize.ColumnNumberToName(i + 1)
		ranges[i] = fmt.Sprintf("'%s'!$%s$%d:$%s$%d", b.details, col, first, col, detailEnd)
	}
	dimIndex := slices.Index(detailDims, dim)
	for i, label := range labels {
		if err := ctx.Err(); err != nil {
			return err
		}
		row := totals[label]
		if err := grand.accumulate(*row); err != nil {
			return err
		}
		values, err := b.metricValues(*row)
		if err != nil {
			return err
		}
		n := first + i
		cells := []any{b.dimensionCell(dim, label)}
		for j, value := range values {
			metric := ranges[len(detailDims)+j]
			formula := "SUM(" + metric + ")"
			if dimIndex >= 0 {
				if dim == "date" || dim == "channel" && label != "" {
					formula = fmt.Sprintf("SUMIF(%s,$A%d,%s)", ranges[dimIndex], n, metric)
				} else {
					// EXACT preserves case, literal wildcard characters, and numeric-looking names.
					formula = fmt.Sprintf("SUMPRODUCT(--EXACT(%s,$A%d),%s)", ranges[dimIndex], n, metric)
				}
			}
			cells = append(cells, excelize.Cell{Value: value, Formula: formula, StyleID: b.metricStyle(j, false)})
		}
		if err := stream.SetRow("A"+strconv.Itoa(n), cells, excelize.RowOpts{Height: 18}); err != nil {
			return err
		}
	}
	totalStyle := b.styles["total"]
	if dim == LogSummaryDimDate {
		totalStyle = b.styles["total_date"]
	}
	cells := []any{excelize.Cell{Value: b.translate(i18n.MsgLogExportSummaryTotal), StyleID: totalStyle}}
	values, err := b.metricValues(grand)
	if err != nil {
		return err
	}
	for j, value := range values {
		col, _ := excelize.ColumnNumberToName(j + 2)
		formula := "0"
		if len(labels) > 0 {
			formula = fmt.Sprintf("SUM(%s%d:%s%d)", col, first, col, first+len(labels)-1)
		}
		cells = append(cells, excelize.Cell{Value: value, Formula: formula, StyleID: b.metricStyle(j, true)})
	}
	if err := stream.SetRow("A"+strconv.Itoa(first+len(labels)), cells, excelize.RowOpts{Height: 18}); err != nil {
		return err
	}
	return stream.Flush()
}
