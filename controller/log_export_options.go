package controller

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"
	"github.com/gin-gonic/gin"
)

func GetLogExportFilterOptions(c *gin.Context) {
	ctx, cancel := context.WithTimeout(c.Request.Context(), 3*time.Second)
	defer cancel()
	employee := isEmployeeExportRoute(c)
	field, keyword := c.Query("field"), c.Query("keyword")
	if len(keyword) > 128 {
		employeeExportError(c, model.ErrEmployeeExportInvalid)
		return
	}
	if !employee && field == "group" {
		names := make([]string, 0)
		search := strings.ToLower(strings.TrimSpace(keyword))
		for name := range ratio_setting.GetGroupRatioCopy() {
			if name != "" && name != "auto" && strings.Contains(strings.ToLower(name), search) {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		items := make([]model.LogExportFilterOption, 0, len(names))
		for _, name := range names {
			items = append(items, model.LogExportFilterOption{Value: name, Label: name})
		}
		common.ApiSuccess(c, gin.H{"items": items, "next_cursor": ""})
		return
	}
	if !employee && (field == "model_name" || field == "token_name") {
		items, next, err := model.LogExportNameOptions(ctx, field, keyword, c.Query("cursor"), c.Query("username"))
		if err != nil {
			logger.LogError(c, "failed to list export name options: "+err.Error())
			common.ApiErrorI18n(c, i18n.MsgDatabaseError)
			return
		}
		common.ApiSuccess(c, gin.H{"items": items, "next_cursor": next})
		return
	}
	if field == "channel" {
		if employee {
			employeeExportError(c, model.ErrEmployeeExportAccess)
			return
		}
		items, next, err := model.LogExportChannelOptions(ctx, keyword, c.Query("cursor"))
		if err != nil {
			if errors.Is(err, model.ErrEmployeeExportInvalid) {
				employeeExportError(c, err)
			} else {
				logger.LogError(c, "failed to list export channel options: "+err.Error())
				common.ApiErrorI18n(c, i18n.MsgDatabaseError)
			}
			return
		}
		common.ApiSuccess(c, gin.H{"items": items, "next_cursor": next})
		return
	}
	if field == "customer" || field == "username" {
		query := model.DB.WithContext(ctx).Model(&model.User{})
		if employee {
			query = query.Where("inviter_id = ? AND role = ?", c.GetInt("id"), common.RoleCommonUser)
		}
		if keyword != "" {
			if userID, err := strconv.Atoi(keyword); err == nil && userID > 0 {
				query = query.Where("id = ? OR username LIKE ? OR display_name LIKE ?", userID, "%"+keyword+"%", "%"+keyword+"%")
			} else {
				query = query.Where("username LIKE ? OR display_name LIKE ?", "%"+keyword+"%", "%"+keyword+"%")
			}
		}
		cursor, _ := strconv.Atoi(c.Query("cursor"))
		var users []struct {
			Id          int
			Username    string
			DisplayName string
		}
		err := query.Select("id, username, display_name").Where("id > ?", cursor).Order("id").Limit(51).Find(&users).Error
		if err != nil {
			employeeExportError(c, err)
			return
		}
		next := ""
		if len(users) > 50 {
			users = users[:50]
			next = strconv.Itoa(users[49].Id)
		}
		items := []model.LogExportFilterOption{}
		for _, user := range users {
			value := user.Username
			if field == "customer" {
				value = strconv.Itoa(user.Id)
			}
			label := user.Username
			if user.DisplayName != "" {
				label += " · " + user.DisplayName
			}
			items = append(items, model.LogExportFilterOption{Value: value, Label: label})
		}
		common.ApiSuccess(c, gin.H{"items": items, "next_cursor": next})
		return
	}
	var ids []int
	if employee {
		if field != "model_name" && field != "token_name" && field != "group" {
			employeeExportError(c, model.ErrEmployeeExportAccess)
			return
		}
		if err := model.AuthorizeEmployeeExport(ctx, c.GetInt("id")); err != nil {
			employeeExportError(c, err)
			return
		}
		template, err := model.LookupEmployeeExportTemplate(ctx, c.Query("template_id"))
		if err != nil {
			employeeExportError(c, err)
			return
		}
		if !slices.Contains(template.AllowedFilters, field) {
			employeeExportError(c, model.ErrEmployeeExportAccess)
			return
		}
		var requested []int
		for _, raw := range c.QueryArray("customer_ids") {
			id, err := strconv.Atoi(raw)
			if err != nil {
				employeeExportError(c, model.ErrEmployeeExportInvalid)
				return
			}
			requested = append(requested, id)
		}
		ids, err = model.ResolveEmployeeExportCustomers(ctx, c.GetInt("id"), requested, len(requested) == 0)
		if err != nil {
			employeeExportError(c, err)
			return
		}
	}
	start, _ := strconv.ParseInt(c.Query("start_timestamp"), 10, 64)
	end, _ := strconv.ParseInt(c.Query("end_timestamp"), 10, 64)
	if start <= 0 || end < start || end-start > operation_setting.GetLogExportSetting().GetAdminMaxRangeSec() {
		employeeExportError(c, model.ErrEmployeeExportInvalid)
		return
	}
	filter := model.LogExportFilter{StartTimestamp: start, EndTimestamp: end}
	if employee {
		if rawType, provided := c.GetQuery("type"); provided {
			logType, err := strconv.Atoi(rawType)
			if err != nil || logType < model.LogTypeUnknown || logType > model.LogTypeLogin {
				employeeExportError(c, model.ErrEmployeeExportInvalid)
				return
			}
			filter.LogType = logType
		}
	}
	items, next, err := model.LogExportFilterOptions(ctx, filter, field, keyword, c.Query("cursor"), ids)
	if err != nil {
		employeeExportError(c, err)
		return
	}
	common.ApiSuccess(c, gin.H{"items": items, "next_cursor": next})
}
