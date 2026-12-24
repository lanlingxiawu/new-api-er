package controller

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"

	"github.com/QuantumNous/new-api/constant"

	"github.com/gin-gonic/gin"
	"github.com/go-playground/validator/v10"
	"gorm.io/gorm"
)

type LoginRequest struct {
	Username          string `json:"username"`
	Password          string `json:"password"`
	PasswordEncrypted string `json:"password_encrypted"`
	EncryptionKeyID   string `json:"encryption_key_id"`
}

func GetPasswordEncryptionKey(c *gin.Context) {
	if !common.PasswordLoginEncryptionEnabled {
		common.ApiSuccess(c, gin.H{"enabled": false})
		return
	}
	keyID, publicKey := common.PasswordEncryptionPublicKey()
	if keyID == "" || publicKey == "" {
		common.ApiErrorT(c, "Database error, please contact the administrator")
		return
	}
	common.ApiSuccess(c, gin.H{
		"enabled":    true,
		"kid":        keyID,
		"public_key": publicKey,
	})
}

func requirePasswordLogin(c *gin.Context) bool {
	common.OptionMapRWMutex.RLock()
	enabled := common.PasswordLoginEnabled
	common.OptionMapRWMutex.RUnlock()
	if !enabled {
		common.ApiErrorT(c, "Password login has been disabled by administrator")
	}
	return enabled
}

func Login(c *gin.Context) {
	if !requirePasswordLogin(c) {
		return
	}
	var loginRequest LoginRequest
	err := common.DecodeJson(c.Request.Body, &loginRequest)
	if err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	username := loginRequest.Username
	password := loginRequest.Password
	if common.PasswordLoginEncryptionEnabled {
		if loginRequest.PasswordEncrypted == "" || loginRequest.EncryptionKeyID == "" {
			common.ApiErrorT(c, "Invalid parameters")
			return
		}
		password, err = common.DecryptPassword(loginRequest.PasswordEncrypted, loginRequest.EncryptionKeyID)
		if err != nil {
			model.CaptureSecurityEvent(c, "auth.login_failed", username, "invalid_credentials", false)
			common.ApiErrorT(c, "Username or password is incorrect, or user has been banned")
			return
		}
	}
	if username == "" || password == "" {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	user := model.User{
		Username: username,
		Password: password,
	}
	err = user.ValidateAndFill()
	if err != nil {
		switch {
		case errors.Is(err, model.ErrDatabase):
			common.SysLog(common.LogText("Login database error for user %s: %v", username, err))
			common.ApiErrorT(c, "Database error, please contact the administrator")
		case errors.Is(err, model.ErrUserEmptyCredentials):
			common.ApiErrorT(c, "Invalid parameters")
		default:
			model.BindAuditLoginTarget(c, user.Id, user.Role)
			if errors.Is(err, model.ErrPasswordMismatch) {
				locked, countErr := model.RecordLoginFailure(user.Id, user.AuthVersion)
				if countErr != nil {
					logger.LogError(c, "failed to record login failure: "+countErr.Error())
					common.ApiErrorI18n(c, i18n.MsgDatabaseError)
					return
				}
				if locked {
					model.CaptureSecurityEvent(c, "auth.login_locked", user.Username, "failure_limit", false)
				}
			}
			model.CaptureSecurityEvent(c, "auth.login_failed", username, "invalid_credentials", false)
			if operation_setting.GetLoginProtectionSetting().Enabled {
				common.ApiErrorI18n(c, i18n.MsgLoginProtectionCredentials)
			} else {
				common.ApiErrorT(c, "Username or password is incorrect, or user has been banned")
			}
		}
		return
	}

	setupLogin(&user, nil, c)
}

// loginMethodFromContext 根据请求路径推导登录方式，用于登录审计日志。
func loginMethodFromContext(c *gin.Context) string {
	if method := c.GetString("login_method"); method != "" {
		return method
	}
	switch c.FullPath() {
	case "/api/user/login":
		return "password"
	case "/api/user/login/2fa":
		return "2fa"
	case "/api/user/passkey/login/finish":
		return "passkey"
	case "/api/oauth/wechat":
		return "wechat"
	case "/api/oauth/telegram/login":
		return "telegram"
	case "/api/oauth/:provider":
		if provider := c.Param("provider"); provider != "" {
			return "oauth:" + provider
		}
		return "oauth"
	default:
		return "unknown"
	}
}

// recordLoginAudit 记录登录成功审计日志（对所有用户启用，仅记录成功，不记录失败）。
func recordLoginAudit(user *model.User, c *gin.Context) {
	method := loginMethodFromContext(c)
	ip := c.ClientIP()
	extra := model.AuditOther{
		LoginMethod: method,
		UserAgent:   c.Request.UserAgent(),
	}
	content := fmt.Sprintf("Logged in successfully via %s", method)
	params := map[string]any{
		"method":      method,
		"subject_ref": model.SecurityAccountRef(user.Username),
	}
	if verifiedMethod := c.GetString("login_verification_method"); verifiedMethod != "" {
		params["verification_method"] = verifiedMethod
	}
	model.RecordLoginLog(user.Id, user.Role, user.Username, content, ip, "login", params, extra, c)
}

// setupLogin evaluates the shared login policy after primary authentication.
// Only a completed Passkey ceremony may go directly to session issuance. A
// pending legacy GitHub binding rewrite travels inside the challenge and is
// written only when the verification completes.
func setupLogin(user *model.User, migration *service.LegacyGitHubMigration, c *gin.Context) {
	challenge, err := service.StartLoginVerification(user, loginMethodFromContext(c), migration)
	if err != nil {
		writeSecurityOperationError(c, err)
		return
	}
	if challenge != nil {
		setAuthNoStore(c)
		common.ApiSuccess(c, challenge)
		return
	}
	setupLoginAtAuthVersion(user, user.AuthVersion, c)
}

func setupLoginAtAuthVersion(user *model.User, expectedAuthVersion int64, c *gin.Context) {
	if user == nil || user.Id <= 0 || user.Status != common.UserStatusEnabled {
		common.ApiErrorT(c, "User has been banned")
		return
	}
	currentUser, err := model.GetSelfUserById(user.Id)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	var bundle *service.AuthBundle
	if expectedAuthVersion > 0 {
		bundle, err = service.CreateLoginSessionAtAuthVersion(
			user.Id,
			expectedAuthVersion,
			loginMethodFromContext(c),
			c.ClientIP(),
			c.Request.UserAgent(),
		)
	} else {
		bundle, err = service.CreateLoginSession(
			user.Id,
			loginMethodFromContext(c),
			c.ClientIP(),
			c.Request.UserAgent(),
		)
	}
	if err != nil {
		writeAuthSessionError(c, err)
		return
	}
	writeLoginResponse(c, currentUser, bundle)
}

func writeLoginResponse(c *gin.Context, user *model.User, bundle *service.AuthBundle) {
	model.BindAuditIdentity(c, user.Id, user.Role, user.AuthVersion, bundle.Session.SID)
	c.Set("login_method", bundle.Session.LoginMethod)
	model.UpdateUserLastLoginAt(user.Id)
	service.WriteRefreshCookie(c, bundle.RefreshToken)
	setAuthNoStore(c)
	recordLoginAudit(user, c)
	c.JSON(http.StatusOK, gin.H{
		"message": "",
		"success": true,
		"data": gin.H{
			"access_token":      bundle.AccessToken,
			"token_type":        bundle.TokenType,
			"access_expires_at": bundle.AccessExpiresAt,
			"session":           bundle.Session,
			"user":              buildSelfUserData(user),
		},
	})
}

func writeUserValidationError(c *gin.Context, err error) {
	var fields validator.ValidationErrors
	if !errors.As(err, &fields) || len(fields) == 0 {
		logger.LogWarn(c, "User input validation failed")
		common.ApiErrorI18n(c, i18n.MsgInvalidParams)
		return
	}
	field := fields[0]
	// 只记录字段和规则，不记录输入值，避免泄露密码等敏感信息。
	logger.LogWarn(c, "User input rejected: "+field.Field()+" "+field.Tag())
	key := i18n.MsgInvalidParams
	switch field.Field() {
	case "Username":
		key = i18n.MsgUserUsernameTooLong
	case "DisplayName":
		key = i18n.MsgUserDisplayNameTooLong
	case "Email":
		key = i18n.MsgUserEmailTooLong
	case "Remark":
		key = i18n.MsgUserRemarkTooLong
	case "Password":
		key = i18n.MsgUserPasswordLengthInvalid
	}
	common.ApiErrorI18n(c, key)
}

// Read the registration and email requirements together so a settings change
// cannot make a single request skip verification and still bind an email.
func passwordRegistrationPolicy() (requireEmail bool, err error) {
	common.OptionMapRWMutex.RLock()
	defer common.OptionMapRWMutex.RUnlock()
	if !common.RegisterEnabled {
		return false, common.NewMessage("New user registration has been disabled by administrator")
	}
	if !common.PasswordRegisterEnabled {
		return false, common.NewMessage("Password registration has been disabled by administrator, please use third-party account verification")
	}
	return common.EmailVerificationEnabled, nil
}

func Register(c *gin.Context) {
	requireEmail, err := passwordRegistrationPolicy()
	if err != nil {
		common.ApiError(c, err)
		return
	}
	var user model.User
	if err := common.DecodeJson(c.Request.Body, &user); err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	user.Username = strings.TrimSpace(user.Username)
	user.Email = model.NormalizeEmail(user.Email)
	if user.Username == "" {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if err := common.Validate.Struct(&user); err != nil {
		writeUserValidationError(c, err)
		return
	}
	verifiedEmail := ""
	if requireEmail {
		if user.Email == "" || user.VerificationCode == "" {
			common.ApiErrorT(c, "Email verification is enabled, please enter email address and verification code")
			return
		}
		if !common.VerifyCodeWithKey(user.Email, user.VerificationCode, common.EmailVerificationPurpose) {
			common.ApiErrorT(c, "Verification code is incorrect or has expired")
			return
		}
		if err := model.EnsureEmailAvailable(user.Email, 0); err != nil {
			if errors.Is(err, model.ErrEmailAlreadyTaken) {
				common.ApiErrorT(c, "Email address is already in use")
				return
			}
			common.ApiErrorT(c, "Database error, please contact the administrator")
			return
		}
		verifiedEmail = user.Email
	}
	exist, err := model.CheckUserExistOrDeleted(user.Username, verifiedEmail)
	if err != nil {
		common.ApiErrorT(c, "Database error, please contact the administrator")
		common.SysLog(common.LogText("CheckUserExistOrDeleted error: %v", err))
		return
	}
	if exist {
		common.ApiErrorT(c, "Username already exists or has been deleted")
		return
	}
	affCode := user.AffCode // this code is the inviter's code, not the user's own code
	inviterId, _ := model.GetUserIdByAffCode(affCode)
	cleanUser := model.User{
		Username:    user.Username,
		Password:    user.Password,
		Email:       verifiedEmail,
		DisplayName: user.Username,
		InviterId:   inviterId,
		Role:        common.RoleCommonUser, // 明确设置角色为普通用户
	}
	// 所有校验都已通过，写库前按 IP 预占名额；避免触发冷却时先作废一次性邮箱验证码。
	finishCooldown, retryAfter, ok := service.ClaimRegisterCooldown(c.Request.Context(), c.ClientIP())
	if !ok {
		common.ApiErrorI18n(c, i18n.MsgUserRegisterTooFrequent, map[string]any{"Seconds": retryAfter})
		return
	}
	// Allow correcting a taken username and IP cooldown, then claim the code atomically before insertion.
	if requireEmail && !common.ConsumeCodeWithKey(verifiedEmail, user.VerificationCode, common.EmailVerificationPurpose) {
		finishCooldown(false)
		common.ApiErrorT(c, "Verification code is incorrect or has expired")
		return
	}
	if err := cleanUser.Insert(inviterId); err != nil {
		finishCooldown(false)
		if errors.Is(err, model.ErrEmailAlreadyTaken) {
			common.ApiErrorT(c, "Email address is already in use")
			return
		}
		common.ApiError(c, err)
		return
	}
	finishCooldown(true)

	// 获取插入后的用户ID
	var insertedUser model.User
	if err := model.DB.Where("username = ?", cleanUser.Username).First(&insertedUser).Error; err != nil {
		common.ApiErrorT(c, "User registration failed or user ID retrieval failed")
		return
	}
	// 生成默认令牌
	if constant.GenerateDefaultToken {
		key, err := common.GenerateKey()
		if err != nil {
			common.ApiErrorT(c, "Failed to generate default token")
			common.SysLog(common.LogText("failed to generate token key: %s", err.Error()))
			return
		}
		// 生成默认令牌
		token := model.Token{
			UserId:             insertedUser.Id, // 使用插入后的用户ID
			Name:               i18n.T(c, i18n.MsgUserDefaultTokenName, map[string]any{"Username": cleanUser.Username}),
			Key:                key,
			CreatedTime:        common.GetTimestamp(),
			AccessedTime:       common.GetTimestamp(),
			ExpiredTime:        -1,     // 永不过期
			RemainQuota:        500000, // 示例额度
			UnlimitedQuota:     true,
			ModelLimitsEnabled: false,
		}
		token.AllowUserQuotaQuery = true
		if setting.DefaultUseAutoGroup {
			token.Group = "auto"
		}
		if err := token.Insert(); err != nil {
			common.ApiErrorT(c, "Failed to create default token")
			return
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
	})
	return
}

func GetAllUsers(c *gin.Context) {
	if c.GetBool("use_access_token") {
		writeAdminTokenUserError(c, service.ErrAdminTokenDenied)
		return
	}
	pageInfo := common.GetPageQuery(c)
	sortOptions := model.NewUserSortOptions(c.Query("sort_by"), c.Query("sort_order"))
	users, total, err := model.GetAllUsers(pageInfo, sortOptions)
	if err != nil {
		common.ApiError(c, err)
		return
	}

	if err := model.FillUserLoginProtection(users); err != nil {
		logger.LogError(c, "failed to load user login restrictions: "+err.Error())
		common.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	pageInfo.SetTotal(int(total))
	pageInfo.SetItems(users)

	common.ApiSuccess(c, pageInfo)
	return
}

func SearchUsers(c *gin.Context) {
	if c.GetBool("use_access_token") {
		listAdminTokenUsers(c)
		return
	}
	keyword := c.Query("keyword")
	group := c.Query("group")
	options := model.UserSearchOptions{Sort: model.NewUserSortOptions(c.Query("sort_by"), c.Query("sort_order"))}
	options.ExclusiveRatioGroup = c.Query("exclusive_ratio_group")
	if value := c.Query("has_exclusive_ratio"); value != "" {
		if value != "true" && value != "false" {
			logger.LogWarn(c, "invalid exclusive ratio search filter")
			common.ApiErrorI18n(c, i18n.MsgInvalidParams)
			return
		}
		present := value == "true"
		options.HasExclusiveRatio = &present
	}
	excludeEmployees := isTruthyQuery(c.Query("exclude_employee")) || isTruthyQuery(c.Query("exclude_employees"))
	excludeAdmins := isTruthyQuery(c.Query("exclude_admin")) || isTruthyQuery(c.Query("exclude_admins"))
	excludeAssignedCustomers := isTruthyQuery(c.Query("exclude_assigned_customer")) || isTruthyQuery(c.Query("exclude_assigned_customers"))
	var role *int
	if roleStr := c.Query("role"); roleStr != "" {
		if parsed, err := strconv.Atoi(roleStr); err == nil {
			role = &parsed
		}
	}
	var status *int
	if statusStr := c.Query("status"); statusStr != "" {
		if parsed, err := strconv.Atoi(statusStr); err == nil {
			status = &parsed
		}
	}
	pageInfo := common.GetPageQuery(c)
	users, total, err := model.SearchUsers(keyword, group, role, status, excludeEmployees, excludeAdmins, excludeAssignedCustomers, pageInfo.GetStartIdx(), pageInfo.GetPageSize(), options)
	if err != nil {
		logger.LogError(c, "failed to search users: "+err.Error())
		common.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}

	if err := model.FillUserLoginProtection(users); err != nil {
		logger.LogError(c, "failed to load user login restrictions: "+err.Error())
		common.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	pageInfo.SetTotal(int(total))
	pageInfo.SetItems(users)
	common.ApiSuccess(c, pageInfo)
	return
}

func isTruthyQuery(value string) bool {
	value = strings.ToLower(strings.TrimSpace(value))
	return value == "1" || value == "true" || value == "yes"
}

func canManageTargetRole(myRole int, targetRole int) bool {
	return myRole == common.RoleRootUser || myRole > targetRole
}

func GetUser(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	user, err := model.GetUserById(id, false)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	myRole := c.GetInt("role")
	if !canManageTargetRole(myRole, user.Role) {
		common.ApiErrorT(c, "No permission to access users of same or higher level")
		return
	}
	if err := model.FillUserLoginProtection([]*model.User{user}); err != nil {
		logger.LogError(c, "failed to load user login restriction: "+err.Error())
		common.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	user.AdminPermissions = authz.Capabilities(user.Id, user.Role)
	tokenPermissions := authz.AdminAccessTokenPermissions()
	currentTokenPermissions, err := authz.ReadCurrentPermissions(c.Request.Context(), user.Id, user.Role, tokenPermissions)
	if err != nil {
		logger.LogError(c, "failed to read administrator token permissions: "+err.Error())
		common.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	if user.AdminPermissions == nil {
		user.AdminPermissions = make(map[string]map[string]bool)
	}
	user.AdminPermissions[authz.ResourceAdminAccessToken] = make(map[string]bool, len(tokenPermissions))
	for _, permission := range tokenPermissions {
		user.AdminPermissions[authz.ResourceAdminAccessToken][permission.Action] = currentTokenPermissions[permission]
	}
	user.ClaudeStreamValidation = user.GetSetting().ClaudeStreamValidation
	user.StreamProtocolValidation = user.GetSetting().StreamProtocolValidation
	ids, parseErr := model.ParseUserChannelExclusions(user.ExcludedChannelIDs)
	if parseErr != nil {
		logger.LogError(c, "invalid stored user channel exclusion policy")
		if err := model.DB.Model(&model.UserChannelExclusion{}).Where("user_id = ?", user.Id).Order("channel_id").Pluck("channel_id", &ids).Error; err != nil {
			logger.LogError(c, common.LogText("failed to read user channel exclusions: %v", err))
			common.ApiErrorI18n(c, i18n.MsgDatabaseError)
			return
		}
	}
	if ids == nil {
		ids = []int{}
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data": struct {
			*model.User
			ExcludedChannelIDs []int `json:"excluded_channel_ids"`
		}{user, ids},
	})
	return
}

type TransferAffQuotaRequest struct {
	Quota int `json:"quota" binding:"required"`
}

func TransferAffQuota(c *gin.Context) {
	if !requirePaymentCompliance(c) {
		return
	}

	id := c.GetInt("id")
	user, err := model.GetUserById(id, true)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	tran := TransferAffQuotaRequest{}
	if err := c.ShouldBindJSON(&tran); err != nil {
		common.ApiError(c, err)
		return
	}
	err = user.TransferAffQuotaToQuota(tran.Quota)
	var message *common.Message
	if errors.As(err, &message) {
		common.ApiError(c, err)
		return
	}
	if err != nil {
		common.ApiErrorT(c, "Transfer failed {{error}}", map[string]any{"error": err.Error()})
		return
	}
	common.ApiSuccessT(c, "Transfer successful", nil)
}

func GetAffCode(c *gin.Context) {
	id := c.GetInt("id")
	user, err := model.GetUserById(id, true)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	if user.AffCode == "" {
		user.AffCode = common.GetRandomString(4)
		if err := user.Update(false); err != nil {
			common.ApiError(c, err)
			return
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    user.AffCode,
	})
	return
}

func GetSelf(c *gin.Context) {
	id := c.GetInt("id")
	userRole := c.GetInt("role")
	user, err := model.GetSelfUserById(id)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	responseData := buildSelfUserData(user)
	// The authenticated role is loaded from GetUserCache. It should equal the
	// row role, but use it for capabilities so GetSelf and login/refresh remain
	// consistent with the authorization decision made for this request.
	permissions := calculateUserPermissions(userRole)
	permissions["admin_permissions"] = authz.Capabilities(id, userRole)
	responseData["permissions"] = permissions

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    responseData,
	})
	return
}

// buildSelfUserData is the single safe dashboard-user DTO used by GetSelf,
// login and refresh. It intentionally excludes password, management PAT and
// administrator-only remarks.
func buildSelfUserData(user *model.User) map[string]any {
	userSetting := user.GetSetting()
	permissions := calculateUserPermissions(user.Role)
	permissions["admin_permissions"] = authz.Capabilities(user.Id, user.Role)
	return map[string]any{
		"id":                user.Id,
		"username":          user.Username,
		"display_name":      user.DisplayName,
		"has_password":      user.HasPassword,
		"role":              user.Role,
		"status":            user.Status,
		"email":             user.Email,
		"github_id":         user.GitHubId,
		"discord_id":        user.DiscordId,
		"oidc_id":           user.OidcId,
		"wechat_id":         user.WeChatId,
		"telegram_id":       user.TelegramId,
		"group":             user.Group,
		"quota":             user.Quota,
		"used_quota":        user.UsedQuota,
		"request_count":     user.RequestCount,
		"aff_code":          user.AffCode,
		"aff_count":         user.AffCount,
		"aff_quota":         user.AffQuota,
		"aff_history_quota": user.AffHistoryQuota,
		"inviter_id":        user.InviterId,
		"linux_do_id":       user.LinuxDOId,
		"setting":           user.Setting,
		"stripe_customer":   user.StripeCustomer,
		"sidebar_modules":   userSetting.SidebarModules, // 正确提取sidebar_modules字段
		"permissions":       permissions,                // 新增权限字段
		"is_employee":       model.IsEmployee(user.Id),  // 是否为启用状态的员工（用于前端控制「我的提成」菜单显隐）
	}
}

// 计算用户权限的辅助函数
func calculateUserPermissions(userRole int) map[string]any {
	permissions := map[string]any{}

	// 根据用户角色计算权限
	if userRole == common.RoleRootUser {
		// 超级管理员不需要边栏设置功能
		permissions["sidebar_settings"] = false
		permissions["sidebar_modules"] = map[string]any{}
	} else if userRole == common.RoleAdminUser {
		// 管理员可以设置边栏，但不包含系统设置功能
		permissions["sidebar_settings"] = true
		permissions["sidebar_modules"] = map[string]any{
			"admin": map[string]any{
				"setting": false, // 管理员不能访问系统设置
			},
		}
	} else {
		// 普通用户只能设置个人功能，不包含管理员区域
		permissions["sidebar_settings"] = true
		permissions["sidebar_modules"] = map[string]any{
			"admin": false, // 普通用户不能访问管理员区域
		}
	}

	return permissions
}

// 根据用户角色生成默认的边栏配置
func generateDefaultSidebarConfig(userRole int) string {
	defaultConfig := map[string]any{}

	// 聊天区域 - 所有用户都可以访问
	defaultConfig["chat"] = map[string]any{
		"enabled":    true,
		"playground": true,
		"chat":       true,
	}

	// 控制台区域 - 所有用户都可以访问
	defaultConfig["console"] = map[string]any{
		"enabled":    true,
		"detail":     true,
		"token":      true,
		"log":        true,
		"midjourney": true,
		"task":       true,
	}

	// 个人中心区域 - 所有用户都可以访问
	defaultConfig["personal"] = map[string]any{
		"enabled":  true,
		"topup":    true,
		"personal": true,
	}

	// 管理员区域 - 根据角色决定
	if userRole == common.RoleAdminUser {
		// 管理员可以访问管理员区域，但不能访问系统设置
		defaultConfig["admin"] = map[string]any{
			"enabled":    true,
			"channel":    true,
			"models":     true,
			"redemption": true,
			"user":       true,
			"setting":    false, // 管理员不能访问系统设置
		}
	} else if userRole == common.RoleRootUser {
		// 超级管理员可以访问所有功能
		defaultConfig["admin"] = map[string]any{
			"enabled":    true,
			"channel":    true,
			"models":     true,
			"redemption": true,
			"user":       true,
			"setting":    true,
		}
	}
	// 普通用户不包含admin区域

	// 转换为JSON字符串
	configBytes, err := common.Marshal(defaultConfig)
	if err != nil {
		common.SysLog(common.LogText("failed to generate the default sidebar config: %s", err.Error()))
		return ""
	}

	return string(configBytes)
}

func GetUserModels(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		id = c.GetInt("id")
	}
	user, err := model.GetUserCache(id)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	groups := service.GetUserUsableGroups(user.Group)
	group := c.Query("group")
	var groupsToQuery []string
	switch {
	case group == "":
		for g := range groups {
			groupsToQuery = append(groupsToQuery, g)
		}
	case group == "auto":
		if _, ok := groups[group]; ok {
			groupsToQuery = service.GetUserAutoGroup(user.Group)
		}
	default:
		if _, ok := groups[group]; ok {
			groupsToQuery = []string{group}
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    service.GetGroupsEnabledModels(groupsToQuery),
	})
}

type updateUserRequest struct {
	model.User
	ClaudeStreamValidation   json.RawMessage `json:"claude_stream_validation"`
	StreamProtocolValidation json.RawMessage `json:"stream_protocol_validation"`
	// These pointer fields intentionally shadow the embedded User JSON fields so
	// an omitted value can be distinguished from an explicit zero (inherit).
	StreamResponseTimeout     *int    `json:"stream_response_timeout"`
	StreamResponseTimeoutMode *string `json:"stream_response_timeout_mode"`
	StreamTotalTimeout        *int    `json:"stream_total_timeout"`
	NonStreamResponseTimeout  *int    `json:"non_stream_response_timeout"`
	NonStreamTotalTimeout     *int    `json:"non_stream_total_timeout"`
	NonStreamTimeoutBilling   *string `json:"non_stream_timeout_billing"`
	RetryTimes                *int    `json:"retry_times"`
	// Omitting group_ratios must inherit the stored rules; only an explicit
	// "{}" clears them. Without the shadow field a caller that leaves the
	// optional field out would silently wipe every exclusive ratio.
	GroupRatios        *string         `json:"group_ratios"`
	ExcludedChannelIDs json.RawMessage `json:"excluded_channel_ids"`
}

// activeGroupRatioCleanups 是包级变量，只为测试能模拟「分组清理进行中」。
var activeGroupRatioCleanups = model.GroupRatioCleanupsActive

// parseStoredUserGroupRatios 按 relay 的语义解析库里已有的专属倍率：null 条目不生效，
// 从结果里剔除并单独列出（库里的 null 早于"拒绝 null"的校验写入）。损坏的值按空表处理。
// 管理端的两个解析函数都不走 ratio_setting.ParseUserGroupRatios：那是 relay 用的解析
// 缓存，管理端的原始串不该挤进去。
func parseStoredUserGroupRatios(raw string) (map[string]float64, []string) {
	if raw == "" || raw == "{}" {
		return map[string]float64{}, nil
	}
	ratios, nullGroups, err := ratio_setting.DecodeUserGroupRatios(raw)
	if err != nil {
		return map[string]float64{}, nil
	}
	return ratios, nullGroups
}

// parseSubmittedUserGroupRatios 解析管理员提交的专属倍率 JSON；空串与 "{}" 得到空表。
// 倍率必须是数字：null 会被解成 0（免费），因此按无效处理并报出分组名——唯一的例外是
// 库里本来就是 null 的分组（storedNull）允许原样回传：表单回传的是它加载到的值，否则
// 一个历史 null 会挡住对该用户的所有编辑。被容忍的 null 按 relay 语义跳过（该分组
// 回落到配置的倍率），skippedNull 报告是否跳过过。
func parseSubmittedUserGroupRatios(raw string, storedNull []string) (ratios map[string]float64, skippedNull bool, err error) {
	if raw == "" || raw == "{}" {
		return map[string]float64{}, false, nil
	}
	ratios, nullGroups, err := ratio_setting.DecodeUserGroupRatios(raw)
	if err != nil {
		return map[string]float64{}, false, err
	}
	for _, name := range nullGroups {
		if !slices.Contains(storedNull, name) {
			return map[string]float64{}, false, &invalidGroupRatioError{Group: name}
		}
	}
	return ratios, len(nullGroups) > 0, nil
}

// invalidGroupRatioError 标出第一个倍率不是数字的分组，供接口返回具体分组名。
type invalidGroupRatioError struct {
	Group string
}

func (e *invalidGroupRatioError) Error() string {
	return "exclusive group ratio for " + e.Group + " is not a number"
}

// changedGroupRatioNames returns the groups whose exclusive ratio is new in next
// or differs from prev, sorted. Entries carried over unchanged are left out on
// purpose: a form round-trips the whole map, and only new or changed rules can
// collide with a cleanup that is still running for their group.
func changedGroupRatioNames(prev, next map[string]float64) []string {
	var names []string
	for name, ratio := range next {
		if old, ok := prev[name]; !ok || old != ratio {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func UpdateUser(c *gin.Context) {
	if c.GetBool("use_access_token") {
		adminTokenUserRequest(c)
		return
	}
	var request updateUserRequest
	err := common.DecodeJson(c.Request.Body, &request)
	updatedUser := request.User
	if updatedUser.AdminPermissions != nil && !validateAdminTokenPermissionEditor(c, updatedUser.AdminPermissions) {
		return
	}
	var streamValidation *bool
	var protocolValidation *bool
	if len(request.StreamProtocolValidation) > 0 {
		if err := common.Unmarshal(request.StreamProtocolValidation, &protocolValidation); err != nil {
			common.ApiErrorI18n(c, i18n.MsgInvalidParams)
			return
		}
	}
	if len(request.ClaudeStreamValidation) > 0 && len(request.StreamProtocolValidation) == 0 {
		if err := common.Unmarshal(request.ClaudeStreamValidation, &streamValidation); err != nil {
			common.ApiErrorI18n(c, i18n.MsgInvalidParams)
			return
		}
	}
	if err != nil || updatedUser.Id == 0 {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	updatedUser.Username = strings.TrimSpace(updatedUser.Username)
	if updatedUser.Username == "" {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if err := common.Validate.StructExcept(&updatedUser, "Password"); err != nil {
		writeUserValidationError(c, err)
		return
	}
	originUser, err := model.GetUserById(updatedUser.Id, false)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	timeoutOverrides := [...]struct {
		requested *int
		target    *int
		original  int
	}{
		{request.StreamResponseTimeout, &updatedUser.StreamResponseTimeout, originUser.StreamResponseTimeout},
		{request.StreamTotalTimeout, &updatedUser.StreamTotalTimeout, originUser.StreamTotalTimeout},
		{request.NonStreamResponseTimeout, &updatedUser.NonStreamResponseTimeout, originUser.NonStreamResponseTimeout},
		{request.NonStreamTotalTimeout, &updatedUser.NonStreamTotalTimeout, originUser.NonStreamTotalTimeout},
	}
	for _, override := range timeoutOverrides {
		if override.requested == nil {
			*override.target = override.original
			continue
		}
		if err := service.ValidateRelayTimeoutOverride(*override.requested); err != nil {
			common.ApiErrorI18n(c, i18n.MsgInvalidParams)
			return
		}
		*override.target = *override.requested
	}
	if request.StreamResponseTimeoutMode == nil {
		updatedUser.StreamResponseTimeoutMode = service.NormalizeRelayStreamResponseTimeoutMode(originUser.StreamResponseTimeoutMode)
	} else {
		if err := service.ValidateRelayStreamResponseTimeoutMode(*request.StreamResponseTimeoutMode); err != nil {
			common.ApiErrorI18n(c, i18n.MsgInvalidParams)
			return
		}
		updatedUser.StreamResponseTimeoutMode = service.NormalizeRelayStreamResponseTimeoutMode(*request.StreamResponseTimeoutMode)
	}
	if request.RetryTimes == nil {
		updatedUser.RetryTimes = originUser.RetryTimes
	} else {
		if err := service.ValidateRetryTimes(*request.RetryTimes); err != nil {
			common.ApiErrorI18n(c, i18n.MsgInvalidParams)
			return
		}
		updatedUser.RetryTimes = *request.RetryTimes
	}
	if request.NonStreamTimeoutBilling == nil {
		updatedUser.NonStreamTimeoutBilling = service.NormalizeNonStreamTimeoutBilling(originUser.NonStreamTimeoutBilling)
	} else {
		if err := service.ValidateNonStreamTimeoutBilling(*request.NonStreamTimeoutBilling); err != nil {
			common.ApiErrorI18n(c, i18n.MsgInvalidParams)
			return
		}
		updatedUser.NonStreamTimeoutBilling = service.NormalizeNonStreamTimeoutBilling(*request.NonStreamTimeoutBilling)
	}
	if updatedUser.Role != common.RoleGuestUser && updatedUser.Role != originUser.Role {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	updatedUser.Role = originUser.Role
	myRole := c.GetInt("role")
	if !canManageTargetRole(myRole, originUser.Role) {
		common.ApiErrorT(c, "No permission to update users of same or higher permission level")
		return
	}
	if !canManageTargetRole(myRole, updatedUser.Role) {
		common.ApiErrorI18n(c, i18n.MsgUserCannotCreateHigherLevel)
		return
	}
	// Per-user exclusive group ratios (admin-only field). The shadow field wins
	// during decoding, so the embedded User's own GroupRatios is never populated
	// and has to be filled in here. The column is only written when this request
	// changes it (on the master, after validation): originUser was read outside
	// the transaction, and writing its value back would restore a ratio that the
	// group-deletion cleanup removed in between.
	writeGroupRatios := false
	writeExclusions := len(request.ExcludedChannelIDs) > 0
	var excludedChannelIDs, removedExcludedChannelIDs []int
	if writeExclusions {
		excludedChannelIDs, err = model.ParseUserChannelExclusions(string(request.ExcludedChannelIDs))
		if err != nil {
			common.ApiErrorI18n(c, i18n.MsgInvalidParams)
			return
		}
		if !authz.Can(c.GetInt("id"), myRole, authz.ChannelRead) || !authz.Can(c.GetInt("id"), myRole, authz.AdminMenuChannelsView) {
			stored, storedErr := model.ParseUserChannelExclusions(originUser.ExcludedChannelIDs)
			if storedErr != nil || !slices.Equal(stored, excludedChannelIDs) {
				common.ApiErrorT(c, "Unauthorized, insufficient privileges")
				return
			}
			writeExclusions = false
		}
	}
	var removedGroupRatios []string
	if request.GroupRatios != nil {
		var ok bool
		updatedUser.GroupRatios, removedGroupRatios, writeGroupRatios, ok = prepareUserGroupRatios(c, originUser.GroupRatios, *request.GroupRatios, true)
		if !ok {
			return
		}
	}
	updatePassword := updatedUser.Password != ""
	auditParams := map[string]any{
		"username": originUser.Username,
		"id":       updatedUser.Id,
	}
	// Resetting a password or rewriting the admin permission matrix changes what
	// the managed account can do or who can sign in to it.
	if updatePassword || updatedUser.AdminPermissions != nil {
		authorization := requireAdminUserProof(c, service.VerificationScopeAdminUserUpdate, service.AdminUserContext{UserID: updatedUser.Id})
		if authorization == nil {
			return
		}
		auditParams["verification_method"] = authorization.Method
		auditParams["password_reset"] = updatePassword
		auditParams["admin_permissions_updated"] = updatedUser.AdminPermissions != nil
	}
	permissionAudit := model.NewAuditChanges()
	authzTouched := false
	auditBefore, auditAfter := model.UserAuditSnapshot(originUser), model.UserAuditSnapshot(&updatedUser)
	for _, key := range []string{"email", "role", "status", "setting"} {
		delete(auditBefore, key)
		delete(auditAfter, key)
	}
	if !writeGroupRatios {
		delete(auditBefore, "group_ratios")
		delete(auditAfter, "group_ratios")
	}
	if !writeExclusions {
		delete(auditBefore, "channel_exclusions")
		delete(auditAfter, "channel_exclusions")
	}
	if updatePassword {
		auditBefore["password"] = false
		auditAfter["password"] = true
	}
	if err := model.DB.Transaction(func(tx *gorm.DB) error {
		if writeExclusions {
			kept, removed, err := model.ReplaceUserChannelExclusions(tx, updatedUser.Id, excludedChannelIDs)
			if err != nil {
				return err
			}
			removedExcludedChannelIDs = removed
			raw, err := common.Marshal(kept)
			if err != nil {
				return err
			}
			updatedUser.ExcludedChannelIDs = string(raw)
			if err := tx.Model(&model.User{}).Where("id = ?", updatedUser.Id).Update("excluded_channel_ids", string(raw)).Error; err != nil {
				return err
			}
		}
		if err := updatedUser.EditWithTxGroupRatios(tx, updatePassword, writeGroupRatios); err != nil {
			return err
		}
		if len(request.StreamProtocolValidation) > 0 {
			if err := model.UpdateUserStreamProtocolValidation(tx, updatedUser.Id, protocolValidation, permissionAudit); err != nil {
				return err
			}
		} else if len(request.ClaudeStreamValidation) > 0 {
			if err := model.UpdateUserClaudeStreamValidation(tx, updatedUser.Id, streamValidation, permissionAudit); err != nil {
				return err
			}
		}
		touched, err := updateAdminPermissionsForUserInTx(c, tx, updatedUser.Id, updatedUser.Role, updatedUser.AdminPermissions, permissionAudit)
		authzTouched = touched
		if err != nil {
			return err
		}
		if authzTouched && updatedUser.AuthVersion <= originUser.AuthVersion {
			updatedUser.AuthVersion, err = model.IncrementUserAuthVersionWithTx(tx, updatedUser.Id)
		}
		return err
	}); err != nil {
		logger.LogError(c, common.LogText("failed to update user: %v", err))
		if errors.Is(err, model.ErrLegacyStreamValidationConflict) {
			common.ApiErrorI18n(c, i18n.MsgStreamValidationLegacyConflict)
			return
		}
		common.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	auditParams["target_role"] = originUser.Role
	if writeExclusions {
		auditAfter["channel_exclusions"] = updatedUser.ExcludedChannelIDs
	}
	model.RequestAuditChanges(c).Merge(permissionAudit)
	model.RequestAuditChanges(c).Add(model.AuditTarget("user", updatedUser.Id, originUser.Username), auditBefore, auditAfter)
	changedFields := make([]string, 0)
	if updatePassword {
		changedFields = append(changedFields, "password")
	}
	if updatedUser.Group != originUser.Group {
		changedFields = append(changedFields, "group")
	}
	if updatedUser.GroupRatios != originUser.GroupRatios {
		changedFields = append(changedFields, "group_ratios")
	}
	if authzTouched {
		changedFields = append(changedFields, "permissions")
	}
	auditParams["admin_permissions_updated"] = authzTouched
	auditParams["changed_fields"] = changedFields
	defer recordManageAuditForUser(c, updatedUser.Id, originUser.Username, "user.update", auditParams)
	var followupError error
	if authzTouched {
		model.BumpSyncTopic(model.SyncTopicAuthz)
		if err := authz.ReloadPolicy(); err != nil {
			followupError = errors.Join(followupError, err)
		}
	}
	if updatedUser.AuthVersion > originUser.AuthVersion {
		if _, err := model.RevokeAllUserSessions(updatedUser.Id, "admin_user_update"); err != nil {
			followupError = errors.Join(followupError, err)
		}
	}
	if err := model.PublishUserAuthCache(updatedUser.Id); err != nil {
		followupError = errors.Join(followupError, err)
	}
	if followupError != nil {
		auditParams["committed"] = true
		auditParams["followup_failed"] = true
		writeCommittedPermissionError(c, followupError)
		return
	}
	if len(removedGroupRatios) > 0 {
		auditParams["removed_group_ratios"] = removedGroupRatios
	}
	if writeExclusions {
		auditParams["excluded_channel_ids_changed"] = originUser.ExcludedChannelIDs != updatedUser.ExcludedChannelIDs
	}
	response := gin.H{
		"success": true,
		"message": "",
	}
	if len(removedGroupRatios) > 0 || len(removedExcludedChannelIDs) > 0 {
		response["data"] = gin.H{"removed_group_ratios": removedGroupRatios, "removed_excluded_channel_ids": removedExcludedChannelIDs}
	}
	c.JSON(http.StatusOK, response)
	return
}

func AdminClearUserBinding(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}

	bindingType := strings.ToLower(strings.TrimSpace(c.Param("binding_type")))
	if bindingType == "" {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}

	user, err := model.GetUserById(id, false)
	if err != nil {
		common.ApiError(c, err)
		return
	}

	myRole := c.GetInt("role")
	if !canManageTargetRole(myRole, user.Role) {
		common.ApiErrorT(c, "No permission to access users of same or higher level")
		return
	}
	authorization := requireAdminUserProof(c, service.VerificationScopeAdminUserBindingClear, service.AdminUserBindingContext{UserID: user.Id, BindingType: bindingType})
	if authorization == nil {
		return
	}

	bindings := map[string]string{"email": user.Email, "github": user.GitHubId, "discord": user.DiscordId, "oidc": user.OidcId, "wechat": user.WeChatId, "telegram": user.TelegramId, "linuxdo": user.LinuxDOId}
	wasBound := bindings[bindingType] != ""
	if err := user.ClearBinding(bindingType); err != nil {
		common.ApiError(c, err)
		return
	}

	model.RequestAuditChanges(c).Add(model.AuditTarget("user", user.Id, user.Username), model.AuditFields{"bound": wasBound}, model.AuditFields{"bound": false})
	recordManageAuditForUser(c, user.Id, user.Username, "user.binding_clear", map[string]any{
		"bindingType":         bindingType,
		"username":            user.Username,
		"verification_method": authorization.Method,
	})

	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "success",
	})
}

func UpdateSelf(c *gin.Context) {
	var requestData map[string]any
	if err := common.DecodeJson(c.Request.Body, &requestData); err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}

	passwordRequested := false
	if value, exists := requestData["password"]; exists && value != nil {
		password, isString := value.(string)
		passwordRequested = !isString || password != ""
	}
	succeeded, notificationFailed := false, false
	if passwordRequested {
		defer func() {
			recordUserSecurityAudit(c, c.GetInt("id"), "user.password_change", map[string]any{"success": succeeded, "notification_failed": notificationFailed})
		}()
	}
	// 检查是否是用户设置更新请求 (sidebar_modules 或 language)
	if sidebarModules, sidebarExists := requestData["sidebar_modules"]; sidebarExists && !passwordRequested {
		userId := c.GetInt("id")
		user, err := model.GetUserById(userId, false)
		if err != nil {
			common.ApiError(c, err)
			return
		}

		// 获取当前用户设置
		currentSetting := user.GetSetting()

		// 更新sidebar_modules字段
		if sidebarModulesStr, ok := sidebarModules.(string); ok {
			currentSetting.SidebarModules = sidebarModulesStr
		}

		err = model.UpdateUserSetting(user.Id, currentSetting, model.RequestAuditChanges(c))
		recordUserSecurityAudit(c, user.Id, "user.settings_update", map[string]any{"success": err == nil})
		if err != nil {
			common.ApiErrorT(c, "Update failed")
			return
		}

		common.ApiSuccessT(c, "Update successful", nil)
		return
	}

	// 检查是否是语言偏好更新请求
	if language, langExists := requestData["language"]; langExists && !passwordRequested {
		userId := c.GetInt("id")
		user, err := model.GetUserById(userId, false)
		if err != nil {
			common.ApiError(c, err)
			return
		}

		// 获取当前用户设置
		currentSetting := user.GetSetting()

		// 更新language字段
		if langStr, ok := language.(string); ok {
			currentSetting.Language = langStr
		}

		err = model.UpdateUserSetting(user.Id, currentSetting, model.RequestAuditChanges(c))
		recordUserSecurityAudit(c, user.Id, "user.settings_update", map[string]any{"success": err == nil})
		if err != nil {
			common.ApiErrorT(c, "Update failed")
			return
		}

		common.ApiSuccessT(c, "Update successful", nil)
		return
	}

	// 原有的用户信息更新逻辑
	var user model.User
	requestDataBytes, err := common.Marshal(requestData)
	if err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if err = common.Unmarshal(requestDataBytes, &user); err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}

	if err := common.Validate.StructExcept(&user, "Password"); err != nil {
		writeUserValidationError(c, err)
		return
	}

	cleanUser := model.User{
		Id:          c.GetInt("id"),
		Username:    user.Username,
		Password:    user.Password,
		DisplayName: user.DisplayName,
	}
	if user.Password != "" {
		identity, ok := middleware.GetStepUpIdentity(c)
		if !ok {
			writeSecurityOperationError(c, service.ErrAuthTokenInvalid)
			return
		}
		current, err := model.GetUserById(identity.UserID, true)
		if err != nil {
			writeSecurityOperationError(c, err)
			return
		}
		firstPassword := current.Password == ""
		scope := service.VerificationScopePasswordChange
		if firstPassword {
			scope = service.VerificationScopePasswordSet
		}
		if middleware.RequireSecurityProof(c, service.VerificationOperation{Scope: scope}) == nil {
			return
		}
		cleanUser.OriginalPassword = user.OriginalPassword
		if err := model.ChangeUserPassword(identity, &cleanUser, firstPassword); err != nil {
			writeSecurityOperationError(c, err)
			return
		}
		succeeded = true
		model.SetAuditEffectiveVersion(c, cleanUser.AuthVersion)
		model.RequestAuditChanges(c).Add(model.SelfAuditTarget("user", cleanUser.Id, cleanUser.Id, current.Username), model.AuditFields{"password": false}, model.AuditFields{"password": true})
		notificationFailed = service.NotifyAccountSecurityChange(service.AccountMailLanguage(c, current.Id), current.Email, i18n.MsgSecurityEventPasswordUpdated) != nil
		if err := model.PublishUserAuthCache(cleanUser.Id); err != nil {
			writeSecurityOperationError(c, err)
			return
		}
		bundle, err := service.AdvanceCurrentSessionToUserVersion(identity, "password_changed")
		if err != nil {
			writeSecurityOperationError(c, err)
			return
		}
		data := authRotationData(bundle)
		data["has_password"] = true
		data["notification_warning"] = notificationFailed
		c.JSON(http.StatusOK, gin.H{
			"success": true,
			"message": "",
			"data":    data,
		})
		return
	}
	audit := model.RequestAuditChanges(c)
	err = cleanUser.Update(false, audit)
	for i := range audit.Targets {
		audit.Targets[i].Visibility = "self"
		audit.Targets[i].OwnerID = cleanUser.Id
	}
	recordUserSecurityAudit(c, cleanUser.Id, "user.profile_update", map[string]any{"success": err == nil})
	if err != nil {
		common.ApiError(c, err)
		return
	}

	c.JSON(http.StatusOK, gin.H{"success": true, "message": ""})
	return
}

func DeleteUser(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		common.ApiError(c, err)
		return
	}
	originUser, err := model.GetUserById(id, false)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	myRole := c.GetInt("role")
	if myRole <= originUser.Role {
		common.ApiErrorT(c, "No permission to update users of same or higher permission level")
		return
	}
	authorization := requireAdminUserProof(c, service.VerificationScopeAdminUserDelete, service.AdminUserContext{UserID: originUser.Id})
	if authorization == nil {
		return
	}
	revokedAccessTokens, err := model.HardDeleteUserById(id)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	auditParams := map[string]any{
		"username":              originUser.Username,
		"id":                    originUser.Id,
		"verification_method":   authorization.Method,
		"revoked_access_tokens": revokedAccessTokens,
	}
	model.RequestAuditChanges(c).Add(model.AuditTarget("user", originUser.Id, originUser.Username), model.UserAuditSnapshot(originUser), nil)
	defer recordManageAuditForUser(c, originUser.Id, originUser.Username, "user.delete", auditParams)
	if err := authz.ReloadPolicy(); err != nil {
		auditParams["committed"] = true
		auditParams["followup_failed"] = true
		writeCommittedPermissionError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
	})
	return
}

func DeleteSelf(c *gin.Context) {
	setAuthNoStore(c)
	succeeded := false
	var revokedAccessTokens int64
	defer func() {
		params := map[string]any{"success": succeeded}
		if succeeded {
			params["revoked_access_tokens"] = revokedAccessTokens
		}
		recordUserSecurityAudit(c, c.GetInt("id"), "user.account_delete", params)
	}()
	if middleware.RequireSecurityProof(c, service.VerificationOperation{Scope: service.VerificationScopeAccountDelete}) == nil {
		return
	}
	identity, _ := middleware.GetStepUpIdentity(c)
	var err error
	if revokedAccessTokens, err = model.DeleteUserForSession(identity); err != nil {
		if errors.Is(err, model.ErrCannotDeleteRootUser) {
			common.ApiErrorT(c, "Cannot delete super administrator account")
			return
		}
		writeSecurityOperationError(c, err)
		return
	}
	succeeded = true
	model.RequestAuditChanges(c).Add(model.SelfAuditTarget("user", identity.UserID, identity.UserID, ""), model.AuditFields{"deleted": false}, model.AuditFields{"deleted": true})
	service.ClearRefreshCookie(c)
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    gin.H{},
	})
}

func CreateUser(c *gin.Context) {
	var user model.User
	request := struct {
		*model.User
		StreamProtocolValidation json.RawMessage `json:"stream_protocol_validation"`
	}{User: &user}
	err := common.DecodeJson(c.Request.Body, &request)
	if err == nil && len(request.StreamProtocolValidation) > 0 {
		err = common.Unmarshal(request.StreamProtocolValidation, &user.StreamProtocolValidation)
		user.ClaudeStreamValidation = nil
	}
	user.Username = strings.TrimSpace(user.Username)
	if user.AdminPermissions != nil && !validateAdminTokenPermissionEditor(c, user.AdminPermissions) {
		return
	}
	if err != nil || user.Username == "" || user.Password == "" {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if err := common.Validate.Struct(&user); err != nil {
		writeUserValidationError(c, err)
		return
	}
	if !common.IsValidateRole(user.Role) {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if user.DisplayName == "" {
		user.DisplayName = user.Username
	}
	myRole := c.GetInt("role")
	if user.Role >= myRole {
		common.ApiErrorT(c, "Cannot create users with permission level equal to or higher than yourself")
		return
	}
	auditParams := map[string]any{"role": user.Role}
	// Creating an administrator grants privilege just like promoting one.
	if user.Role >= common.RoleAdminUser {
		authorization := requireAdminUserProof(c, service.VerificationScopeAdminUserCreate, service.AdminUserCreateContext{Role: user.Role})
		if authorization == nil {
			return
		}
		auditParams["verification_method"] = authorization.Method
	}
	// Even for admin users, we cannot fully trust them!
	cleanUser := model.User{
		Username:    user.Username,
		Password:    user.Password,
		DisplayName: user.DisplayName,
		Role:        user.Role, // 保持管理员设置的角色
	}
	permissionAudit := model.NewAuditChanges()
	authzTouched := false
	if err := model.DB.Transaction(func(tx *gorm.DB) error {
		if err := cleanUser.InsertWithTx(tx, 0); err != nil {
			return err
		}
		if user.StreamProtocolValidation != nil {
			if err := model.UpdateUserStreamProtocolValidation(tx, cleanUser.Id, user.StreamProtocolValidation, permissionAudit); err != nil {
				return err
			}
		} else if user.ClaudeStreamValidation != nil {
			if err := model.UpdateUserClaudeStreamValidation(tx, cleanUser.Id, user.ClaudeStreamValidation, permissionAudit); err != nil {
				return err
			}
		}
		touched, err := updateAdminPermissionsForUserInTx(c, tx, cleanUser.Id, cleanUser.Role, user.AdminPermissions, permissionAudit)
		authzTouched = touched
		return err
	}); err != nil {
		common.ApiError(c, err)
		return
	}
	model.RequestAuditChanges(c).Merge(permissionAudit)
	var permissionReloadError error
	if authzTouched {
		model.BumpSyncTopic(model.SyncTopicAuthz)
		permissionReloadError = authz.ReloadPolicy()
	}
	cleanUser.FinishInsert(0)

	auditParams["username"] = cleanUser.Username
	model.RequestAuditChanges(c).Add(model.AuditTarget("user", cleanUser.Id, cleanUser.Username), nil, model.UserAuditSnapshot(&cleanUser))
	recordManageAuditForUser(c, cleanUser.Id, cleanUser.Username, "user.create", auditParams)
	if permissionReloadError != nil {
		writeCommittedPermissionError(c, permissionReloadError)
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
	})
	return
}

func updateAdminPermissionsForUserInTx(c *gin.Context, tx *gorm.DB, userID int, userRole int, permissions map[string]map[string]bool, audit ...*model.AuditChanges) (bool, error) {
	if permissions == nil {
		if userRole < common.RoleAdminUser && c.GetInt("role") == common.RoleRootUser {
			return authz.ClearUserAuthorizationInTx(tx, userID, audit...)
		}
		return false, nil
	}
	if c.GetInt("role") != common.RoleRootUser {
		return false, fmt.Errorf("only root can update admin permissions")
	}
	if userRole < common.RoleAdminUser {
		return authz.ClearUserAuthorizationInTx(tx, userID, audit...)
	}
	return authz.UpdateUserPermissionsInTx(tx, userID, permissions, audit...)
}

type ManageRequest struct {
	Id     int    `json:"id"`
	Action string `json:"action"`
	Value  int    `json:"value"`
	Mode   string `json:"mode"`
}

// ManageUser Only admin user can do this
func ManageUser(c *gin.Context) {
	if c.GetBool("use_access_token") {
		adminTokenUserRequest(c)
		return
	}
	var req ManageRequest
	err := common.DecodeJson(c.Request.Body, &req)

	if err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}
	if req.Action == "add_quota" {
		manageUserQuota(c, req)
		return
	}
	var user model.User
	err = model.DB.Unscoped().Where("id = ?", req.Id).First(&user).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		common.ApiErrorT(c, "User does not exist")
		return
	}
	if err != nil {
		logger.LogError(c, "failed to load managed user: "+err.Error())
		common.ApiErrorI18n(c, i18n.MsgDatabaseError)
		return
	}
	myRole := c.GetInt("role")
	if !canManageTargetRole(myRole, user.Role) {
		common.ApiErrorT(c, "No permission to update users of same or higher permission level")
		return
	}
	if req.Action == "unlock_login" {
		if _, ok := middleware.GetSessionAuthIdentity(c); !ok {
			c.AbortWithStatus(http.StatusForbidden)
			return
		}
		if user.DeletedAt.Valid {
			common.ApiErrorI18n(c, i18n.MsgLoginProtectionTarget)
			return
		}
		authorization := requireAdminUserProof(c, service.VerificationScopeAdminUserManage, service.AdminUserManageContext{UserID: user.Id, Action: req.Action})
		if authorization == nil {
			return
		}
		changed, err := model.UnlockUserLogin(user.Id)
		if err != nil {
			logger.LogError(c, "failed to unlock user login: "+err.Error())
			common.ApiErrorI18n(c, i18n.MsgDatabaseError)
			return
		}
		recordManageAuditForUser(c, user.Id, user.Username, "user.manage", map[string]any{"action": req.Action, "changed": changed, "verification_method": authorization.Method})
		common.ApiSuccess(c, nil)
		return
	}
	previousStatus, previousRole := user.Status, user.Role
	deleteSnapshot := model.UserAuditSnapshot(&user)
	switch req.Action {
	case "disable":
		user.Status = common.UserStatusDisabled
		if user.Role == common.RoleRootUser {
			common.ApiErrorT(c, "Cannot disable super administrator user")
			return
		}
	case "enable":
		user.Status = common.UserStatusEnabled
	case "delete":
		if user.Role == common.RoleRootUser {
			common.ApiErrorT(c, "Cannot delete super administrator account")
			return
		}
		authorization := requireAdminUserProof(c, service.VerificationScopeAdminUserDelete, service.AdminUserContext{UserID: user.Id})
		if authorization == nil {
			return
		}
		revokedAccessTokens, err := user.Delete()
		if err != nil {
			common.ApiError(c, err)
			return
		}
		// 删除用户后，强制清理 Redis 中所有该用户令牌的缓存，
		// 避免已缓存的令牌在 TTL 过期前仍能通过 TokenAuth 校验。
		if err := model.InvalidateUserTokensCache(user.Id); err != nil {
			common.SysLog(common.LogText("failed to invalidate tokens cache for user %d: %s", user.Id, err.Error()))
		}
		model.RequestAuditChanges(c).Add(model.AuditTarget("user", user.Id, user.Username), deleteSnapshot, nil)
		recordManageAuditForUser(c, user.Id, user.Username, "user.manage", map[string]any{
			"action":                req.Action,
			"username":              user.Username,
			"id":                    user.Id,
			"verification_method":   authorization.Method,
			"revoked_access_tokens": revokedAccessTokens,
		})
		c.JSON(http.StatusOK, gin.H{
			"success": true,
			"message": "",
		})
		return
	case "promote":
		if myRole != common.RoleRootUser {
			common.ApiErrorT(c, "Regular administrators cannot promote other users to administrator")
			return
		}
		if user.Role >= common.RoleAdminUser {
			common.ApiErrorT(c, "This user is already an administrator")
			return
		}
		user.Role = common.RoleAdminUser
	case "demote":
		if user.Role == common.RoleRootUser {
			common.ApiErrorT(c, "Cannot demote super administrator user")
			return
		}
		if user.Role == common.RoleCommonUser {
			common.ApiErrorT(c, "This user is already a common user")
			return
		}
		user.Role = common.RoleCommonUser
	default:
		common.ApiErrorT(c, "Invalid parameters")
		return
	}

	authorization := requireAdminUserProof(c, service.VerificationScopeAdminUserManage, service.AdminUserManageContext{UserID: user.Id, Action: req.Action})
	if authorization == nil {
		return
	}
	permissionAudit := model.NewAuditChanges()
	roleChanged := req.Action == "demote" || req.Action == "promote"
	if roleChanged {
		if err := model.DB.Transaction(func(tx *gorm.DB) error {
			if err := user.UpdateWithTx(tx, false, permissionAudit); err != nil {
				return err
			}
			_, err := authz.ClearUserAuthorizationInTx(tx, user.Id, permissionAudit)
			return err
		}); err != nil {
			common.ApiError(c, err)
			return
		}
	} else if err := user.Update(false, model.RequestAuditChanges(c)); err != nil {
		common.ApiError(c, err)
		return
	}
	auditParams := map[string]any{
		"action":              req.Action,
		"username":            user.Username,
		"id":                  user.Id,
		"changed":             user.Status != previousStatus || user.Role != previousRole,
		"verification_method": authorization.Method,
	}
	model.RequestAuditChanges(c).Merge(permissionAudit)
	defer recordManageAuditForUser(c, user.Id, user.Username, "user.manage", auditParams)
	var followupError error
	if roleChanged {
		model.BumpSyncTopic(model.SyncTopicAuthz)
		if err := authz.ReloadPolicy(); err != nil {
			followupError = errors.Join(followupError, err)
		}
		if err := model.PublishUserAuthCache(user.Id); err != nil {
			followupError = errors.Join(followupError, err)
		}
		reason := "admin_" + req.Action
		if _, err := model.RevokeAllUserSessions(user.Id, reason); err != nil {
			followupError = errors.Join(followupError, err)
		}
	}
	// Only PAT/relay token caches still need explicit invalidation; deleting the
	// user hash would discard the freshly published auth-version floor.
	if err := model.InvalidateUserTokensCache(user.Id); err != nil {
		common.SysLog(common.LogText("failed to invalidate tokens cache for user %d: %s", user.Id, err.Error()))
	}
	if followupError != nil {
		auditParams["committed"] = true
		auditParams["followup_failed"] = true
		writeCommittedPermissionError(c, followupError)
		return
	}
	clearUser := model.User{
		Role:   user.Role,
		Status: user.Status,
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    clearUser,
	})
	return
}

type topUpRequest struct {
	Key string `json:"key"`
}

var topUpLocks sync.Map
var topUpCreateLock sync.Mutex

type topUpTryLock struct {
	ch chan struct{}
}

func newTopUpTryLock() *topUpTryLock {
	return &topUpTryLock{ch: make(chan struct{}, 1)}
}

func (l *topUpTryLock) TryLock() bool {
	select {
	case l.ch <- struct{}{}:
		return true
	default:
		return false
	}
}

func (l *topUpTryLock) Unlock() {
	select {
	case <-l.ch:
	default:
	}
}

func getTopUpLock(userID int) *topUpTryLock {
	if v, ok := topUpLocks.Load(userID); ok {
		return v.(*topUpTryLock)
	}
	topUpCreateLock.Lock()
	defer topUpCreateLock.Unlock()
	if v, ok := topUpLocks.Load(userID); ok {
		return v.(*topUpTryLock)
	}
	l := newTopUpTryLock()
	topUpLocks.Store(userID, l)
	return l
}

func TopUp(c *gin.Context) {
	if !operation_setting.IsPaymentComplianceConfirmed() {
		common.ApiErrorT(c, "Payment, redemption, subscription, and invitation reward features are disabled. The administrator must confirm compliance terms before enabling them.")
		return
	}

	id := c.GetInt("id")
	lock := getTopUpLock(id)
	if !lock.TryLock() {
		common.ApiErrorT(c, "Top-up is processing, please try again later")
		return
	}
	defer lock.Unlock()
	req := topUpRequest{}
	err := c.ShouldBindJSON(&req)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	quota, err := model.Redeem(req.Key, id)
	if err != nil {
		// 不向用户暴露兑换失败的细分原因，避免攻击者根据错误类型判断兑换码状态。
		common.ApiErrorT(c, "Redemption failed, please try again later")
		logger.LogError(c, common.LogText("failed to redeem key %s for user %d: %s", req.Key, id, err.Error()))
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    quota,
	})
}

type UpdateUserSettingRequest struct {
	QuotaWarningType                 string  `json:"notify_type"`
	QuotaWarningThreshold            float64 `json:"quota_warning_threshold"`
	QuotaWarningEnabled              *bool   `json:"quota_warning_enabled,omitempty"`
	AccountSecurityNotifyEnabled     *bool   `json:"account_security_notify_enabled,omitempty"`
	WebhookUrl                       string  `json:"webhook_url,omitempty"`
	WebhookSecret                    string  `json:"webhook_secret,omitempty"`
	NotificationEmail                string  `json:"notification_email,omitempty"`
	BarkUrl                          string  `json:"bark_url,omitempty"`
	GotifyUrl                        string  `json:"gotify_url,omitempty"`
	GotifyToken                      string  `json:"gotify_token,omitempty"`
	GotifyPriority                   int     `json:"gotify_priority,omitempty"`
	UpstreamModelUpdateNotifyEnabled *bool   `json:"upstream_model_update_notify_enabled,omitempty"`
	ChannelNotifyEnabled             *bool   `json:"channel_notify_enabled,omitempty"`
	AcceptUnsetModelRatioModel       bool    `json:"accept_unset_model_ratio_model"`
	RecordIpLog                      bool    `json:"record_ip_log"`
}

func UpdateUserSetting(c *gin.Context) {
	var req UpdateUserSettingRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		common.ApiErrorT(c, "Invalid parameters")
		return
	}

	// 验证预警类型
	if req.QuotaWarningType != dto.NotifyTypeEmail && req.QuotaWarningType != dto.NotifyTypeWebhook && req.QuotaWarningType != dto.NotifyTypeBark && req.QuotaWarningType != dto.NotifyTypeGotify {
		common.ApiErrorT(c, "Invalid warning type")
		return
	}

	// 验证预警阈值，0 表示使用系统默认阈值
	if req.QuotaWarningThreshold < 0 {
		common.ApiErrorT(c, "Reminder threshold cannot be negative")
		return
	}

	// 如果是webhook类型,验证webhook地址
	if req.QuotaWarningType == dto.NotifyTypeWebhook {
		if req.WebhookUrl == "" {
			common.ApiErrorT(c, "Webhook URL cannot be empty")
			return
		}
		// 验证URL格式
		if _, err := url.ParseRequestURI(req.WebhookUrl); err != nil {
			common.ApiErrorT(c, "Invalid Webhook URL")
			return
		}
	}

	// 如果是邮件类型，验证邮箱地址
	if req.QuotaWarningType == dto.NotifyTypeEmail && req.NotificationEmail != "" {
		// 验证邮箱格式
		if !strings.Contains(req.NotificationEmail, "@") {
			common.ApiErrorT(c, "Invalid email address")
			return
		}
	}

	// 如果是Bark类型，验证Bark URL
	if req.QuotaWarningType == dto.NotifyTypeBark {
		if req.BarkUrl == "" {
			common.ApiErrorT(c, "Bark push URL cannot be empty")
			return
		}
		// 验证URL格式
		if _, err := url.ParseRequestURI(req.BarkUrl); err != nil {
			common.ApiErrorT(c, "Invalid Bark push URL")
			return
		}
		// 检查是否是HTTP或HTTPS
		if !strings.HasPrefix(req.BarkUrl, "https://") && !strings.HasPrefix(req.BarkUrl, "http://") {
			common.ApiErrorT(c, "URL must start with http:// or https://")
			return
		}
	}

	// 如果是Gotify类型，验证Gotify URL和Token
	if req.QuotaWarningType == dto.NotifyTypeGotify {
		if req.GotifyUrl == "" {
			common.ApiErrorT(c, "Gotify server URL cannot be empty")
			return
		}
		if req.GotifyToken == "" {
			common.ApiErrorT(c, "Gotify token cannot be empty")
			return
		}
		// 验证URL格式
		if _, err := url.ParseRequestURI(req.GotifyUrl); err != nil {
			common.ApiErrorT(c, "Invalid Gotify server URL")
			return
		}
		// 检查是否是HTTP或HTTPS
		if !strings.HasPrefix(req.GotifyUrl, "https://") && !strings.HasPrefix(req.GotifyUrl, "http://") {
			common.ApiErrorT(c, "URL must start with http:// or https://")
			return
		}
	}

	userId := c.GetInt("id")
	user, err := model.GetUserById(userId, true)
	if err != nil {
		common.ApiError(c, err)
		return
	}
	// 从已保存的设置出发，语言、侧边栏、扣费策略等不由此表单管理的字段保持不变；
	// 请求未携带的开关也保持原值
	settings := user.GetSetting()
	settings.NotifyType = req.QuotaWarningType
	settings.QuotaWarningThreshold = req.QuotaWarningThreshold
	settings.AcceptUnsetRatioModel = req.AcceptUnsetModelRatioModel
	settings.RecordIpLog = req.RecordIpLog
	if req.QuotaWarningEnabled != nil {
		settings.QuotaWarningEnabled = req.QuotaWarningEnabled
	}
	if req.AccountSecurityNotifyEnabled != nil {
		settings.AccountSecurityNotifyEnabled = req.AccountSecurityNotifyEnabled
	}
	if user.Role >= common.RoleAdminUser {
		if req.UpstreamModelUpdateNotifyEnabled != nil {
			settings.UpstreamModelUpdateNotifyEnabled = *req.UpstreamModelUpdateNotifyEnabled
		}
		if req.ChannelNotifyEnabled != nil {
			settings.ChannelNotifyEnabled = req.ChannelNotifyEnabled
		}
	}

	// 只保留所选通知方式的配置，其他方式的配置清空
	settings.WebhookUrl, settings.WebhookSecret = "", ""
	settings.NotificationEmail = ""
	settings.BarkUrl = ""
	settings.GotifyUrl, settings.GotifyToken, settings.GotifyPriority = "", "", 0
	switch req.QuotaWarningType {
	case dto.NotifyTypeWebhook:
		settings.WebhookUrl = req.WebhookUrl
		settings.WebhookSecret = req.WebhookSecret
	case dto.NotifyTypeEmail:
		settings.NotificationEmail = req.NotificationEmail
	case dto.NotifyTypeBark:
		settings.BarkUrl = req.BarkUrl
	case dto.NotifyTypeGotify:
		settings.GotifyUrl = req.GotifyUrl
		settings.GotifyToken = req.GotifyToken
		// Gotify优先级范围0-10，超出范围则使用默认值5
		if req.GotifyPriority < 0 || req.GotifyPriority > 10 {
			settings.GotifyPriority = 5
		} else {
			settings.GotifyPriority = req.GotifyPriority
		}
	}

	// 更新用户设置
	settingErr := model.UpdateUserSetting(user.Id, settings, model.RequestAuditChanges(c))
	recordUserSecurityAudit(c, user.Id, "user.settings_update", map[string]any{"success": settingErr == nil})
	if settingErr != nil {
		common.ApiErrorT(c, "Update failed")
		return
	}

	common.ApiSuccessT(c, "Settings updated", nil)
}
