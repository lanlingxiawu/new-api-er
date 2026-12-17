package model

import (
	"context"
	"encoding/base64"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
)

type LogExportFilterOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// LogExportChannelOptions searches channel metadata rather than sampled logs.
// A numeric keyword also remains usable for historical logs after channel deletion.
func LogExportChannelOptions(ctx context.Context, keyword, cursor string) ([]LogExportFilterOption, string, error) {
	after := 0
	if cursor != "" {
		var err error
		after, err = strconv.Atoi(cursor)
		if err != nil || after < 0 {
			return nil, "", ErrEmployeeExportInvalid
		}
	}
	keyword = strings.TrimSpace(keyword)
	id, idErr := strconv.Atoi(strings.TrimPrefix(keyword, "#"))
	if idErr == nil && id == 0 {
		if after == 0 {
			return []LogExportFilterOption{{Value: "0", Label: "0"}}, "", nil
		}
		return []LogExportFilterOption{}, "", nil
	}
	query := DB.WithContext(ctx).Model(&Channel{}).Select("id, name").Where("id > ?", after).Order("id")
	items := make([]LogExportFilterOption, 0, 50)
	if keyword != "" {
		pattern := "%" + strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(strings.ToLower(keyword)) + "%"
		query = query.Where("LOWER(name) LIKE ? ESCAPE '!'", pattern)
	}
	if idErr == nil && id > 0 {
		query = query.Where("id <> ?", id)
	}
	if idErr == nil && id > 0 && after == 0 {
		// Resolve the exact ID first so name matches cannot push it off page one.
		var channel Channel
		if err := DB.WithContext(ctx).Select("id, name").Where("id = ?", id).Find(&channel).Error; err != nil {
			return nil, "", err
		}
		value := strconv.Itoa(id)
		label := channel.Name
		if label == "" {
			label = value
		}
		items = append(items, LogExportFilterOption{Value: value, Label: label})
	}
	limit := 50 - len(items)
	var channels []struct {
		Id   int
		Name string
	}
	if err := query.Limit(limit + 1).Find(&channels).Error; err != nil {
		return nil, "", err
	}
	next := ""
	if len(channels) > limit {
		channels = channels[:limit]
		next = strconv.Itoa(channels[limit-1].Id)
	}
	for _, channel := range channels {
		value := strconv.Itoa(channel.Id)
		label := channel.Name
		if label == "" {
			label = value
		}
		items = append(items, LogExportFilterOption{Value: value, Label: label})
	}
	return items, next, nil
}

// LogExportModelOptions pages model metadata, optionally restricted to usable groups.
func LogExportModelOptions(ctx context.Context, keyword, cursor string, groups []string) ([]LogExportFilterOption, string, error) {
	if groups != nil && len(groups) == 0 {
		return []LogExportFilterOption{}, "", nil
	}
	query := DB.WithContext(ctx).Model(&Ability{}).Where("model > ?", cursor)
	if groups != nil {
		query = query.Where(commonGroupCol+" IN ?", groups)
	}
	if search := strings.ToLower(strings.TrimSpace(keyword)); search != "" {
		pattern := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(search)
		query = query.Where("LOWER(model) LIKE ? ESCAPE '!'", "%"+pattern+"%")
	}
	var names []string
	if err := query.Distinct("model").Order("model").Limit(51).Pluck("model", &names).Error; err != nil {
		return nil, "", err
	}
	next := ""
	if len(names) > 50 {
		names = names[:50]
		next = names[49]
	}
	items := make([]LogExportFilterOption, 0, len(names))
	for _, name := range names {
		items = append(items, LogExportFilterOption{Value: name, Label: name})
	}
	return items, next, nil
}

// LogExportNameOptions pages distinct catalog names in the same order as its cursor.
func LogExportNameOptions(ctx context.Context, field, keyword, cursor, username string) ([]LogExportFilterOption, string, error) {
	if field == "model_name" {
		return LogExportModelOptions(ctx, keyword, cursor, nil)
	}
	if field != "token_name" {
		return nil, "", ErrEmployeeExportInvalid
	}
	query := DB.WithContext(ctx).Model(&Token{})
	if username != "" {
		owner := DB.Model(&User{}).Select("id").Where("username = ?", username)
		query = query.Where("user_id IN (?)", owner)
	}
	query = query.Where("name > ?", cursor)
	if search := strings.ToLower(strings.TrimSpace(keyword)); search != "" {
		pattern := strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(search)
		query = query.Where("LOWER(name) LIKE ? ESCAPE '!'", "%"+pattern+"%")
	}
	var names []string
	if err := query.Distinct("name").Order("name").Limit(51).Pluck("name", &names).Error; err != nil {
		return nil, "", err
	}
	next := ""
	if len(names) > 50 {
		names = names[:50]
		next = names[49]
	}
	items := make([]LogExportFilterOption, 0, len(names))
	for _, name := range names {
		items = append(items, LogExportFilterOption{Value: name, Label: name})
	}
	return items, next, nil
}

// LogExportFilterOptions samples a bounded keyset page, never a full-table DISTINCT.
func LogExportFilterOptions(ctx context.Context, filter LogExportFilter, field, keyword, cursor string, customerIDs []int) ([]LogExportFilterOption, string, error) {
	fields := map[string]string{"model_name": "model_name", "token_name": "token_name", "group": logGroupCol, "channel": "channel_id"}
	column, ok := fields[field]
	if !ok {
		return nil, "", ErrEmployeeExportInvalid
	}
	var after *logExportCursor
	if cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil {
			return nil, "", ErrEmployeeExportInvalid
		}
		after = &logExportCursor{}
		if err := common.Unmarshal(raw, after); err != nil {
			return nil, "", ErrEmployeeExportInvalid
		}
	}
	tx := LOG_DB.WithContext(ctx).Model(&Log{}).Where("logs.created_at >= ? AND logs.created_at <= ?", filter.StartTimestamp, filter.EndTimestamp)
	if filter.LogType != 0 {
		tx = tx.Where("logs.type = ?", filter.LogType)
	}
	if customerIDs != nil {
		if len(customerIDs) == 0 {
			return []LogExportFilterOption{}, "", nil
		}
		tx = tx.Where("logs.user_id IN ?", customerIDs)
	}
	// Search within the candidate page below. Applying LIKE before LIMIT makes
	// a missing keyword read the entire history window without a next cursor.
	order := "logs.created_at, logs.id"
	selected := "logs.id, logs.created_at, logs." + column
	if usingClickHouseLogDB() {
		order = "logs.created_at, logs.request_id"
		selected += ", logs.request_id"
	}
	if after != nil {
		if usingClickHouseLogDB() {
			tx = tx.Where("logs.created_at > ? OR (logs.created_at = ? AND logs.request_id > ?)", after.CreatedAt, after.CreatedAt, after.RequestId)
		} else {
			tx = tx.Where("logs.created_at > ? OR (logs.created_at = ? AND logs.id > ?)", after.CreatedAt, after.CreatedAt, after.Id)
		}
	}
	var logs []*Log
	if err := tx.Select(selected).Order(order).Limit(500).Find(&logs).Error; err != nil {
		return nil, "", err
	}
	items := []LogExportFilterOption{}
	seen := map[string]bool{}
	for _, log := range logs {
		value := log.ModelName
		switch field {
		case "token_name":
			value = log.TokenName
		case "group":
			value = log.Group
		case "channel":
			value = strconv.Itoa(log.ChannelId)
		}
		if value != "" && !seen[value] && strings.Contains(strings.ToLower(value), strings.ToLower(keyword)) {
			items = append(items, LogExportFilterOption{Value: value, Label: value})
			seen[value] = true
		}
	}
	next := ""
	if len(logs) == 500 {
		raw, err := common.Marshal(nextLogExportCursor(logs))
		if err != nil {
			return nil, "", err
		}
		next = base64.RawURLEncoding.EncodeToString(raw)
	}
	return items, next, nil
}
