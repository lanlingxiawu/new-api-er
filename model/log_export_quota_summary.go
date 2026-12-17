package model

import (
	"errors"
	"math"
	"slices"
	"strings"
	"time"
)

const (
	QuotaSummaryDimDate        = "date"
	QuotaSummaryDimTokenName   = "token_name"
	QuotaSummaryDimChannelName = "channel_name"
	QuotaSummaryDimModel       = "model_name"
)

var quotaSummaryDimensions = []string{
	QuotaSummaryDimDate,
	QuotaSummaryDimTokenName,
	QuotaSummaryDimChannelName,
	QuotaSummaryDimModel,
}

var errQuotaSummaryOverflow = errors.New("quota summary metric overflow")

func QuotaSummaryDimensions() []string {
	return slices.Clone(quotaSummaryDimensions)
}

func NormalizeQuotaSummaryDimensions(dims []string) ([]string, error) {
	if len(dims) == 0 {
		return nil, ErrLogSummaryNoDimensions
	}
	seen := make(map[string]bool, len(dims))
	for _, dim := range dims {
		dim = strings.TrimSpace(dim)
		if !slices.Contains(quotaSummaryDimensions, dim) || seen[dim] {
			return nil, ErrLogSummaryUnknownDimension
		}
		seen[dim] = true
	}
	out := make([]string, 0, len(seen))
	for _, dim := range quotaSummaryDimensions {
		if seen[dim] {
			out = append(out, dim)
		}
	}
	return out, nil
}

func quotaSummaryDimensionAvailable(dim string, columns []string) bool {
	switch dim {
	case QuotaSummaryDimDate:
		return slices.Contains(columns, "hour") || slices.Contains(columns, "created_at")
	case QuotaSummaryDimTokenName:
		return slices.Contains(columns, "token_id") || slices.Contains(columns, "token_name")
	case QuotaSummaryDimChannelName:
		return slices.Contains(columns, "channel_id") || slices.Contains(columns, "channel_name")
	case QuotaSummaryDimModel:
		return slices.Contains(columns, "model_name")
	default:
		return false
	}
}

func ValidateQuotaExportShape(job *LogExportJob) error {
	if len(job.Columns) == 0 {
		return ErrLogExportDataSource
	}
	mode := job.Mode
	if mode == "" {
		mode = LogExportModeDetail
	}
	if !slices.Contains([]string{LogExportModeDetail, LogExportModeSummary, LogExportModeBoth}, mode) {
		return ErrLogExportDataSource
	}
	if mode == LogExportModeDetail {
		if len(job.SummaryDims) != 0 {
			return ErrLogExportDataSource
		}
		return nil
	}
	_, err := NormalizeQuotaSummaryDimensions(job.SummaryDims)
	if err != nil {
		return errors.Join(ErrLogExportDataSource, err)
	}
	if job.EmployeeScope != nil {
		for _, dim := range job.SummaryDims {
			if !quotaSummaryDimensionAvailable(dim, job.Columns) {
				return ErrEmployeeExportAccess
			}
		}
	}
	return nil
}

type quotaSummaryKey struct {
	Date      string
	TokenID   int
	ChannelID int
	Model     string
}

type quotaSummaryRow struct {
	Calls         int64
	TokenUsed     int64
	CacheRead     int64
	CacheCreation int64
	Quota         int64
}

func quotaSummaryAdd(x, y int64) (int64, error) {
	if (y > 0 && x > math.MaxInt64-y) || (y < 0 && x < math.MinInt64-y) {
		return 0, errQuotaSummaryOverflow
	}
	return x + y, nil
}

func (r *quotaSummaryRow) accumulate(row quotaSummaryRow) (err error) {
	if r.Calls, err = quotaSummaryAdd(r.Calls, row.Calls); err != nil {
		return err
	}
	if r.TokenUsed, err = quotaSummaryAdd(r.TokenUsed, row.TokenUsed); err != nil {
		return err
	}
	if r.CacheRead, err = quotaSummaryAdd(r.CacheRead, row.CacheRead); err != nil {
		return err
	}
	if r.CacheCreation, err = quotaSummaryAdd(r.CacheCreation, row.CacheCreation); err != nil {
		return err
	}
	r.Quota, err = quotaSummaryAdd(r.Quota, row.Quota)
	return err
}

type quotaSummaryAccumulator struct {
	dims       []string
	rows       map[quotaSummaryKey]*quotaSummaryRow
	maxGroups  int
	loc        *time.Location
	userKnown  bool
	singleUser bool
	userID     int
	username   string
}

func newQuotaSummaryAccumulator(dims []string, loc *time.Location, maxGroups int) (*quotaSummaryAccumulator, error) {
	normalized, err := NormalizeQuotaSummaryDimensions(dims)
	if err != nil {
		return nil, err
	}
	return &quotaSummaryAccumulator{
		dims: normalized, rows: make(map[quotaSummaryKey]*quotaSummaryRow, 1024),
		maxGroups: maxGroups, loc: loc, singleUser: true,
	}, nil
}

func (a *quotaSummaryAccumulator) Add(row *QuotaData) error {
	if !a.userKnown {
		a.userKnown, a.userID, a.username = true, row.UserID, row.Username
	} else if a.userID != row.UserID || a.username != row.Username {
		a.singleUser = false
	}
	key := quotaSummaryKey{}
	for _, dim := range a.dims {
		switch dim {
		case QuotaSummaryDimDate:
			key.Date = time.Unix(row.CreatedAt, 0).In(a.loc).Format(time.DateOnly)
		case QuotaSummaryDimTokenName:
			key.TokenID = row.TokenID
		case QuotaSummaryDimChannelName:
			key.ChannelID = row.ChannelID
		case QuotaSummaryDimModel:
			key.Model = row.ModelName
		}
	}
	current, ok := a.rows[key]
	if !ok {
		if len(a.rows) >= a.maxGroups {
			return ErrLogSummaryTooManyGroups
		}
		current = &quotaSummaryRow{}
		a.rows[key] = current
	}
	return current.accumulate(quotaSummaryRow{
		Calls: int64(row.Count), TokenUsed: int64(row.TokenUsed),
		CacheRead: row.CacheReadTokens, CacheCreation: row.CacheCreationTokens, Quota: int64(row.Quota),
	})
}

func (a *quotaSummaryAccumulator) Groups() int {
	return len(a.rows)
}

func quotaSummaryKeyLess(a, b quotaSummaryKey) bool {
	if a.Date != b.Date {
		return a.Date < b.Date
	}
	if a.TokenID != b.TokenID {
		return a.TokenID < b.TokenID
	}
	if a.ChannelID != b.ChannelID {
		return a.ChannelID < b.ChannelID
	}
	return a.Model < b.Model
}
