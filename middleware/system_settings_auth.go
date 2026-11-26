package middleware

import (
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/QuantumNous/new-api/service/settingsaccess"
	"github.com/gin-gonic/gin"
)

// SystemSettingsScopeContextKey carries the scope this middleware authorized.
// It is set on every request the middleware lets through: the granted scope for
// a scoped caller, "" for a root caller that named no scope. Handlers must
// authorize against this value instead of re-reading the scope themselves.
const SystemSettingsScopeContextKey = "system_settings_scope"

const systemSettingsAllowedKeysContextKey = "system_settings_allowed_keys"

// AllowsSystemSettingsOption enforces the field intersection for legacy grants.
func AllowsSystemSettingsOption(c *gin.Context, key string) bool {
	if strings.HasPrefix(key, "audit_security_setting.") && c.GetInt("role") != common.RoleRootUser {
		return false
	}
	scope := c.GetString(SystemSettingsScopeContextKey)
	if scope != "" && !settingsaccess.AllowsOption(scope, key) {
		return false
	}
	if value, exists := c.Get(systemSettingsAllowedKeysContextKey); exists {
		_, allowed := value.(map[string]struct{})[key]
		return allowed
	}
	return true
}

type systemSettingsScopeRequest struct {
	Scope string `json:"scope"`
}

func RequireSystemSettingsScope(action string) func(c *gin.Context) {
	return func(c *gin.Context) {
		scope := strings.TrimSpace(c.Query("scope"))
		if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
			// Handlers behind this middleware decode the body as JSON. Accepting any
			// other media type would let the scope come from a different reading of
			// the same bytes (form / multipart) than the one the handler acts on.
			if c.ContentType() != gin.MIMEJSON {
				common.ApiErrorI18n(c, i18n.MsgInvalidParams)
				c.Abort()
				return
			}
			var request systemSettingsScopeRequest
			if err := common.UnmarshalBodyReusable(c, &request); err != nil {
				common.ApiErrorI18n(c, i18n.MsgInvalidParams)
				c.Abort()
				return
			}
			scope = strings.TrimSpace(request.Scope)
		}

		role := c.GetInt("role")
		if (scope == settingsaccess.ScopeAuditSecurityMonitor || scope == settingsaccess.ScopeModelSquareOrder) && role != common.RoleRootUser {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		if scope == "" {
			if role == common.RoleRootUser {
				c.Set(SystemSettingsScopeContextKey, "")
				c.Next()
				return
			}
			common.ApiErrorI18n(c, i18n.MsgInvalidParams)
			c.Abort()
			return
		}
		if _, ok := settingsaccess.Resolve(scope); !ok {
			common.ApiErrorI18n(c, i18n.MsgInvalidParams)
			c.Abort()
			return
		}

		permission := authz.Permission{Resource: authz.SystemSettingsResource(scope), Action: action}
		switch scope {
		case settingsaccess.ScopeVeridropDetection:
			permission = authz.Permission{Resource: authz.ResourceAdminMenuVeridropDetection, Action: action}
		case settingsaccess.ScopeCommissionTierReset:
			// 提成周期重置配置属于员工管理页，不是系统设置页的分区：门槛与同一张卡片上的
			// 「立即重置」「安全切换」一致（员工管理菜单只注册了 view 动作）。
			permission = authz.AdminMenuEmployeesView
		}
		allowed := authz.Can(c.GetInt("id"), role, permission)
		if sources := settingsaccess.CompatibilitySources(scope); len(sources) > 0 && !allowed {
			permitted := make(map[string]struct{})
			for _, source := range sources {
				if !authz.Can(c.GetInt("id"), role, authz.Permission{Resource: authz.SystemSettingsResource(source), Action: action}) {
					continue
				}
				keys, _ := settingsaccess.OptionKeys(source)
				for key := range keys {
					if settingsaccess.AllowsOption(scope, key) {
						permitted[key] = struct{}{}
					}
				}
			}
			allowed = len(permitted) > 0
			c.Set(systemSettingsAllowedKeysContextKey, permitted)
		}
		if !allowed && scope == settingsaccess.ScopeChannelProfitPreview && action == authz.ActionView {
			allowed = authz.Can(c.GetInt("id"), role, authz.ChannelSensitiveWrite)
		}
		if !allowed {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
				"success": false,
				"message": common.TranslateMessage(c, i18n.MsgAuthInsufficientPrivilege),
			})
			return
		}

		c.Set(SystemSettingsScopeContextKey, scope)
		c.Next()
	}
}
