package router

import (
	"net/http"

	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/service/authz"

	// Import oauth package to register providers via init()
	_ "github.com/QuantumNous/new-api/oauth"

	"github.com/gin-contrib/gzip"
	"github.com/gin-gonic/gin"
)

// SetApiRouter 注册管理 API 及分组鉴权；通用流式诊断沿用 claude-diagnostic 路径并额外挂载 RootAuth。
// 参数 router：应用 Gin 路由引擎，函数在其上注册路由和中间件，无返回值。
func SetApiRouter(router *gin.Engine) {
	// Token-validated file download: no gzip re-compression, no AdminAuth headers needed.
	router.GET("/dl/ledger/:token", controller.AdminDownloadLedgerExport)
	// Log export parts: same pattern, plus Range/resumable download via http.ServeContent.
	router.GET("/dl/log-export/:token", controller.DownloadLogExport)
	// Public read-only share page. Its data endpoint is protected by a rotating
	// password and an additional public-query rate limit.
	router.GET("/price_monitor/view", middleware.GlobalWebRateLimit(), controller.PriceMonitorView)

	apiRouter := router.Group("/api")
	apiRouter.Use(middleware.RouteTag("api"))
	apiRouter.Use(gzip.Gzip(gzip.DefaultCompression))
	apiRouter.Use(middleware.AccessTokenAudit())
	apiRouter.Use(middleware.BodyStorageCleanup()) // Clean up request body storage
	apiRouter.Use(middleware.GlobalAPIRateLimit())
	anonymousRequestBodyLimit := middleware.AnonymousRequestBodyLimit()
	{
		apiRouter.GET("/setup", controller.GetSetup)
		apiRouter.POST("/setup", anonymousRequestBodyLimit, controller.PostSetup)
		apiRouter.GET("/status", controller.GetStatus)
		apiRouter.GET("/uptime/status", controller.GetUptimeKumaStatus)
		apiRouter.GET("/models", middleware.UserAuth(), controller.DashboardListModels)
		apiRouter.GET("/status/test", middleware.AdminAuth(), controller.TestStatus)
		apiRouter.GET("/notice", controller.GetNotice)
		apiRouter.GET("/user-agreement", controller.GetUserAgreement)
		apiRouter.GET("/privacy-policy", controller.GetPrivacyPolicy)
		apiRouter.GET("/about", controller.GetAbout)
		//apiRouter.GET("/midjourney", controller.GetMidjourney)
		apiRouter.GET("/home_page_content", controller.GetHomePageContent)
		apiRouter.GET("/pricing", middleware.DisableCache(), middleware.HeaderNavModuleAuth("pricing"), controller.GetPricing)
		perfMetricsRoute := apiRouter.Group("/perf-metrics")
		perfMetricsRoute.Use(middleware.DisableCache(), middleware.HeaderNavModulePublicOrUserAuth("pricing"))
		{
			perfMetricsRoute.GET("/summary", controller.GetPerfMetricsSummary)
			perfMetricsRoute.GET("", controller.GetPerfMetrics)
		}
		apiRouter.GET("/rankings", middleware.HeaderNavModuleAuth("rankings"), controller.GetRankings)
		apiRouter.GET("/verification", middleware.DisableCache(), middleware.EmailVerificationRateLimit(), middleware.TurnstileCheck(), controller.SendEmailVerification)
		apiRouter.GET("/reset_password", middleware.DisableCache(), middleware.CriticalRateLimit(), middleware.EmailVerificationRateLimit(), middleware.TurnstileCheck(), controller.SendPasswordResetEmail)
		apiRouter.POST("/user/reset", middleware.DisableCache(), middleware.CriticalRateLimit(), anonymousRequestBodyLimit, controller.ResetPassword)
		// OAuth routes - specific routes must come before :provider wildcard
		apiRouter.POST("/oauth/state", middleware.CriticalRateLimit(), middleware.DisableCache(), middleware.TryUserAuth(), anonymousRequestBodyLimit, controller.GenerateOAuthCode)
		apiRouter.POST("/oauth/email/bind/start", middleware.UserAuth(), middleware.UserCriticalRateLimit("account-security"), middleware.EmailVerificationRateLimit(), middleware.DisableCache(), controller.EmailBindStart)
		apiRouter.POST("/oauth/email/bind/resend", middleware.UserAuth(), middleware.UserCriticalRateLimit("account-security"), middleware.EmailVerificationRateLimit(), middleware.DisableCache(), controller.EmailBindResend)
		apiRouter.POST("/oauth/email/bind", middleware.UserAuth(), middleware.UserCriticalRateLimit("account-security"), middleware.DisableCache(), controller.EmailBind)
		// WeChat uses its existing authorization-code service.
		apiRouter.GET("/oauth/wechat", middleware.CriticalRateLimit(), middleware.DisableCache(), controller.WeChatAuth)
		apiRouter.POST("/oauth/wechat/bind", middleware.UserAuth(), middleware.UserCriticalRateLimit(), controller.WeChatBind)
		apiRouter.GET("/oauth/telegram/login", middleware.CriticalRateLimit(), middleware.DisableCache(), controller.TelegramLegacyAuth)
		apiRouter.POST("/oauth/telegram/bind/start", middleware.UserAuth(), middleware.UserCriticalRateLimit(), middleware.DisableCache(), controller.TelegramLegacyAuth)
		apiRouter.GET("/oauth/telegram/bind/:flow_token", middleware.CriticalRateLimit(), middleware.DisableCache(), controller.TelegramLegacyAuth)
		// Standard OAuth providers (GitHub, Discord, OIDC, LinuxDO, Telegram) - unified route
		apiRouter.GET("/oauth/:provider", middleware.CriticalRateLimit(), middleware.DisableCache(), middleware.TryUserAuth(), controller.HandleOAuth)
		apiRouter.GET("/ratio_config", middleware.PublicQueryRateLimit(), controller.GetRatioConfig)

		// 汇率接口（公开，前端 5min 缓存）
		apiRouter.GET("/exchange-rate/usd-cny", controller.GetUSDCNYRate)

		apiRouter.POST("/stripe/webhook", anonymousRequestBodyLimit, controller.StripeWebhook)
		apiRouter.POST("/creem/webhook", anonymousRequestBodyLimit, controller.CreemWebhook)
		apiRouter.POST("/waffo/webhook", anonymousRequestBodyLimit, controller.WaffoWebhook)
		apiRouter.POST("/infini/webhook", anonymousRequestBodyLimit, controller.InfiniWebhook)
		// :env separates test vs prod URLs so the operator can register each
		// in Pancake's matching webhook slot; handler enforces env match.
		apiRouter.POST("/waffo-pancake/webhook/:env", anonymousRequestBodyLimit, controller.WaffoPancakeWebhook)
		apiRouter.POST("/alipay/notify", controller.AlipayNotify)
		apiRouter.GET("/alipay/notify", controller.AlipayNotify)
		apiRouter.POST("/wechat/notify", controller.WechatNotify)

		// Universal secure verification routes
		apiRouter.GET("/verify/methods", middleware.UserAuth(), middleware.DisableCache(), controller.GetVerificationMethods)
		apiRouter.POST("/verify", middleware.UserAuth(), middleware.UserCriticalRateLimit("security-verification"), middleware.DisableCache(), controller.UniversalVerify)

		userRoute := apiRouter.Group("/user")
		{
			userRoute.POST("/auth/refresh", middleware.SessionCookieOriginGuard(), middleware.SessionCriticalRateLimit(), middleware.DisableCache(), controller.RefreshAuth)
			userRoute.POST("/auth/logout", middleware.SessionCookieOriginGuard(), middleware.SessionCriticalRateLimit(), middleware.DisableCache(), controller.AuthLogout)
			userRoute.POST("/register", middleware.CriticalRateLimit(), anonymousRequestBodyLimit, middleware.TurnstileCheck(), controller.Register)
			userRoute.GET("/login/encryption-key", middleware.DisableCache(), controller.GetPasswordEncryptionKey)
			userRoute.POST("/login", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, middleware.TurnstileCheck(), controller.Login)
			userRoute.POST("/login/2fa", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.Verify2FALogin)
			userRoute.POST("/login/verify", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.VerifyLogin)
			userRoute.POST("/login/passkey/begin", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.LoginPasskeyBegin)
			userRoute.POST("/login/passkey/finish", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.LoginPasskeyFinish)
			userRoute.POST("/passkey/login/begin", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.PasskeyLoginBegin)
			userRoute.POST("/passkey/login/finish", middleware.CriticalRateLimit(), middleware.DisableCache(), anonymousRequestBodyLimit, controller.PasskeyLoginFinish)
			//userRoute.POST("/tokenlog", middleware.CriticalRateLimit(), controller.TokenLog)
			userRoute.POST("/epay/notify", anonymousRequestBodyLimit, controller.EpayNotify)
			userRoute.GET("/epay/notify", controller.EpayNotify)
			userRoute.GET("/groups", controller.GetUserGroups)

			selfRoute := userRoute.Group("/")
			selfRoute.Use(middleware.DisableCache(), middleware.UserAuth())
			{
				selfRoute.GET("/sessions", middleware.DisableCache(), controller.GetLoginSessions)
				selfRoute.DELETE("/sessions/:sid", middleware.DisableCache(), controller.DeleteLoginSession)
				selfRoute.POST("/sessions/revoke-others", middleware.DisableCache(), controller.RevokeOtherLoginSessions)
				selfRoute.GET("/self/groups", controller.GetUserGroups)
				selfRoute.GET("/self", controller.GetSelf)
				selfRoute.GET("/models", controller.GetUserModels)
				selfRoute.PUT("/self", middleware.UserCriticalRateLimit(), middleware.DisableCache(), controller.UpdateSelf)
				selfRoute.DELETE("/self", middleware.DisableCache(), controller.DeleteSelf)
				accessTokenRoute := selfRoute.Group("/access_tokens")
				accessTokenRoute.Use(middleware.DisableCache())
				{
					accessTokenRoute.GET("", controller.ListAccessTokens)
					accessTokenRoute.GET("/catalog", controller.GetAccessTokenCatalog)
					accessTokenRoute.GET("/scopes", controller.GetAccessTokenScopes)
					accessTokenRoute.POST("", middleware.UserCriticalRateLimit("access-token"), controller.CreateAccessToken)
					accessTokenRoute.PATCH("/:id", middleware.UserCriticalRateLimit("access-token"), controller.UpdateAccessToken)
					accessTokenRoute.DELETE("/:id", middleware.UserCriticalRateLimit("access-token"), controller.DeleteAccessToken)
					accessTokenRoute.DELETE("/legacy", middleware.UserCriticalRateLimit("access-token"), controller.RevokeLegacyAccessToken)
				}
				selfRoute.GET("/passkey", controller.PasskeyStatus)
				selfRoute.POST("/passkey/register/begin", middleware.UserCriticalRateLimit("security-verification"), middleware.DisableCache(), controller.PasskeyRegisterBegin)
				selfRoute.POST("/passkey/register/finish", middleware.UserCriticalRateLimit("security-verification"), middleware.DisableCache(), controller.PasskeyRegisterFinish)
				selfRoute.POST("/passkey/verify/begin", middleware.UserCriticalRateLimit("security-verification"), middleware.DisableCache(), controller.PasskeyVerifyBegin)
				selfRoute.POST("/passkey/verify/finish", middleware.UserCriticalRateLimit("security-verification"), middleware.DisableCache(), controller.PasskeyVerifyFinish)
				selfRoute.DELETE("/passkey", middleware.DisableCache(), controller.PasskeyDelete)
				selfRoute.GET("/aff", controller.GetAffCode)
				selfRoute.GET("/topup/info", controller.GetTopUpInfo)
				selfRoute.GET("/topup/self", controller.GetUserTopUps)
				selfRoute.GET("/topup/self/export", controller.ExportUserTopUps)
				selfRoute.POST("/topup", middleware.UserCriticalRateLimit(), controller.TopUp)
				selfRoute.POST("/pay", middleware.UserCriticalRateLimit(), controller.RequestEpay)
				selfRoute.POST("/amount", controller.RequestAmount)
				selfRoute.POST("/stripe/pay", middleware.UserCriticalRateLimit(), controller.RequestStripePay)
				selfRoute.POST("/stripe/amount", controller.RequestStripeAmount)
				selfRoute.POST("/creem/pay", middleware.UserCriticalRateLimit(), controller.RequestCreemPay)
				selfRoute.POST("/waffo/amount", controller.RequestWaffoAmount)
				selfRoute.POST("/waffo/pay", middleware.UserCriticalRateLimit(), controller.RequestWaffoPay)
				selfRoute.POST("/waffo-pancake/amount", controller.RequestWaffoPancakeAmount)
				selfRoute.POST("/waffo-pancake/pay", middleware.UserCriticalRateLimit(), controller.RequestWaffoPancakePay)
				selfRoute.POST("/alipay/amount", controller.RequestAlipayAmount)
				selfRoute.POST("/alipay/pay", middleware.UserCriticalRateLimit(), controller.RequestAlipayPay)
				selfRoute.POST("/wechat/amount", controller.RequestWechatAmount)
				selfRoute.POST("/wechat/pay", middleware.UserCriticalRateLimit(), controller.RequestWechatPay)
				selfRoute.GET("/wechat/order", controller.RequestWechatOrderQuery)
				selfRoute.POST("/infini/amount", controller.RequestInfiniAmount)
				selfRoute.POST("/infini/pay", middleware.UserCriticalRateLimit(), controller.RequestInfiniPay)
				selfRoute.POST("/aff_transfer", middleware.UserCriticalRateLimit("aff-transfer"), controller.TransferAffQuota)
				selfRoute.PUT("/setting", controller.UpdateUserSetting)

				// 2FA routes
				selfRoute.GET("/2fa/status", controller.Get2FAStatus)
				selfRoute.POST("/2fa/setup", middleware.UserCriticalRateLimit("security-verification"), middleware.DisableCache(), controller.Setup2FA)
				selfRoute.POST("/2fa/enable", middleware.UserCriticalRateLimit("security-verification"), middleware.DisableCache(), controller.Enable2FA)
				selfRoute.POST("/2fa/disable", middleware.DisableCache(), controller.Disable2FA)
				selfRoute.POST("/2fa/backup_codes", middleware.DisableCache(), controller.RegenerateBackupCodes)

				// Check-in routes
				selfRoute.GET("/checkin", controller.GetCheckinStatus)
				selfRoute.POST("/checkin", middleware.TurnstileCheck(), controller.DoCheckin)

				// Custom OAuth bindings
				selfRoute.GET("/oauth/bindings", controller.GetUserOAuthBindings)
				selfRoute.DELETE("/oauth/bindings/:provider_id", controller.UnbindCustomOAuth)

				// Employee self-query routes
				selfRoute.GET("/employee/profile", controller.GetMyEmployeeProfile)
				selfRoute.GET("/employee/commission", controller.GetMyCommissionLogs)
				selfRoute.GET("/employee/commission/monthly", controller.GetMyCommissionResetPeriodStats)
				selfRoute.GET("/employee/commission/calendar", controller.GetMyCommissionCalendarStats)
				selfRoute.GET("/employee/commission/summary", controller.GetMyCommissionSummary)
			}

			// Employee customer management (employee self)
			employeeCustomerRoute := userRoute.Group("/employee/customers")
			employeeCustomerRoute.Use(middleware.DisableCache(), middleware.UserAuth())
			{
				employeeCustomerRoute.GET("", controller.EmployeeListCustomers)
				employeeCustomerRoute.POST("", controller.EmployeeCreateCustomer)
				employeeCustomerRoute.GET("/quota-logs", controller.EmployeeListQuotaLogs)
				employeeCustomerRoute.GET("/audit", controller.EmployeeCustomersAuditLogs)
				employeeCustomerRoute.GET("/security/alerts", controller.EmployeeCustomersSecurityAlerts)
				employeeCustomerRoute.GET("/security/pending-count", controller.EmployeeCustomersSecurityPendingCount)
				employeeCustomerRoute.GET("/:id", controller.EmployeeGetCustomer)
				employeeCustomerRoute.PUT("/:id", controller.EmployeeUpdateCustomer)
				employeeCustomerRoute.GET("/:id/audit", controller.EmployeeCustomerAuditLogs)
				employeeCustomerRoute.GET("/:id/security/alerts", controller.EmployeeCustomerSecurityAlerts)
				employeeCustomerRoute.GET("/:id/security/alerts/:alert_id", controller.EmployeeCustomerSecurityAlert)
				employeeCustomerRoute.POST("/:id/security/alerts/:alert_id/actions", controller.EmployeeCustomerSecurityAction)
				// Employee user-profile editing is temporarily disabled.
				// employeeCustomerRoute.PUT("/:id/user", controller.EmployeeUpdateCustomerUser)
				// Employee quota adjustment is temporarily disabled.
				// employeeCustomerRoute.POST("/:id/quota", controller.EmployeeTransferQuota)
			}

			adminRoute := userRoute.Group("/")
			adminRoute.Use(middleware.AdminAuth(), middleware.RequirePermission(authz.AdminMenuUsersView))
			{
				adminRoute.GET("/", controller.GetAllUsers)
				adminRoute.GET("/topup", controller.GetAllTopUps)
				adminRoute.GET("/topup/export", controller.ExportAllTopUps)
				adminRoute.POST("/topup/platform-status", middleware.UserCriticalRateLimit(), controller.AdminQueryTopUpPlatformStatus)
				adminRoute.POST("/topup/complete", controller.AdminCompleteTopUp)
				adminRoute.POST("/topup/reconcile", middleware.UserCriticalRateLimit(), controller.AdminReconcileTopUp)
				adminRoute.GET("/search", controller.SearchUsers)
				adminRoute.GET("/:id/oauth/bindings", controller.GetUserOAuthBindingsByAdmin)
				adminRoute.DELETE("/:id/oauth/bindings/:provider_id", controller.UnbindCustomOAuthByAdmin)
				adminRoute.DELETE("/:id/bindings/:binding_type", controller.AdminClearUserBinding)
				adminRoute.GET("/:id", controller.GetUser)
				adminRoute.POST("/", controller.CreateUser)
				adminRoute.POST("/manage", controller.ManageUser)
				adminRoute.PUT("/", controller.UpdateUser)
				adminRoute.PUT("/:id/channel-exclusions", middleware.RequirePermission(authz.AdminMenuChannelsView), controller.UpdateUserChannelExclusions)
				adminRoute.DELETE("/:id", controller.DeleteUser)
				adminRoute.DELETE("/:id/tokens", middleware.DisableCache(), middleware.UserCriticalRateLimit(), controller.AdminClearUserAPIKeys)
				adminRoute.DELETE("/:id/access_tokens", middleware.DisableCache(), middleware.UserCriticalRateLimit(), controller.AdminClearUserAccessTokens)
				adminRoute.DELETE("/:id/reset_passkey", controller.AdminResetPasskey)

				// Admin 2FA routes
				adminRoute.GET("/2fa/stats", controller.Admin2FAStats)
				adminRoute.DELETE("/:id/2fa", controller.AdminDisable2FA)
			}
		}

		// Subscription billing (plans, purchase, admin management)
		subscriptionRoute := apiRouter.Group("/subscription")
		subscriptionRoute.Use(middleware.UserAuth())
		{
			subscriptionRoute.GET("/plans", controller.GetSubscriptionPlans)
			subscriptionRoute.GET("/self", controller.GetSubscriptionSelf)
			subscriptionRoute.PUT("/self/preference", controller.UpdateSubscriptionPreference)
			subscriptionRoute.POST("/balance/pay", middleware.UserCriticalRateLimit(), controller.SubscriptionRequestBalancePay)
			subscriptionRoute.POST("/epay/pay", middleware.UserCriticalRateLimit(), controller.SubscriptionRequestEpay)
			subscriptionRoute.POST("/stripe/pay", middleware.UserCriticalRateLimit(), controller.SubscriptionRequestStripePay)
			subscriptionRoute.POST("/creem/pay", middleware.UserCriticalRateLimit(), controller.SubscriptionRequestCreemPay)
			subscriptionRoute.POST("/waffo-pancake/pay", middleware.UserCriticalRateLimit(), controller.SubscriptionRequestWaffoPancakePay)
		}
		subscriptionAdminRoute := apiRouter.Group("/subscription/admin")
		subscriptionAdminRoute.Use(middleware.AdminAuth(), middleware.RequirePermission(authz.AdminMenuSubscriptionsView))
		{
			subscriptionAdminRoute.GET("/plans", controller.AdminListSubscriptionPlans)
			subscriptionAdminRoute.POST("/plans", controller.AdminCreateSubscriptionPlan)
			subscriptionAdminRoute.PUT("/plans/:id", controller.AdminUpdateSubscriptionPlan)
			subscriptionAdminRoute.PATCH("/plans/:id", controller.AdminUpdateSubscriptionPlanStatus)
			subscriptionAdminRoute.POST("/bind", controller.AdminBindSubscription)
			subscriptionAdminRoute.POST("/plans/:id/subscriptions/reset", controller.AdminResetPlanSubscriptions)

			// User subscription management (admin)
			subscriptionAdminRoute.GET("/users/:id/subscriptions", controller.AdminListUserSubscriptions)
			subscriptionAdminRoute.POST("/users/:id/subscriptions", controller.AdminCreateUserSubscription)
			subscriptionAdminRoute.POST("/users/:id/subscriptions/reset", controller.AdminResetUserSubscriptionsByPlan)
			subscriptionAdminRoute.POST("/user_subscriptions/:id/invalidate", controller.AdminInvalidateUserSubscription)
			subscriptionAdminRoute.DELETE("/user_subscriptions/:id", controller.AdminDeleteUserSubscription)
		}

		// Employee management (admin)
		employeeAdminRoute := apiRouter.Group("/admin/employee")
		employeeAdminRoute.Use(middleware.AdminAuth())
		{
			employeeAdminRoute.GET("", middleware.RequirePermission(authz.AdminMenuEmployeesView), controller.AdminListEmployees)
			employeeAdminRoute.POST("", middleware.RequirePermission(authz.AdminMenuEmployeesView), controller.AdminCreateEmployee)
			employeeAdminRoute.PUT("/:id", middleware.RequirePermission(authz.AdminMenuEmployeesView), controller.AdminUpdateEmployee)
			employeeAdminRoute.DELETE("/:id", middleware.RequirePermission(authz.AdminMenuEmployeesView), controller.AdminDeleteEmployee)
			employeeAdminRoute.GET("/commission", middleware.RequirePermission(authz.AdminMenuEmployeesView), controller.AdminListCommissionLogs)
			employeeAdminRoute.GET("/commission/channels", middleware.RequirePermission(authz.AdminMenuEmployeesView), controller.AdminListCommissionChannelOptions)
			employeeAdminRoute.GET("/commission/monthly", middleware.RequirePermission(authz.AdminMenuEmployeesView), controller.AdminListCommissionResetPeriodStats)
			employeeAdminRoute.GET("/commission/calendar", middleware.RequirePermission(authz.AdminMenuEmployeesView), controller.AdminCommissionCalendarStats)
			employeeAdminRoute.GET("/commission/monthly-export", middleware.RequirePermission(authz.AdminMenuEmployeesView), controller.AdminCommissionMonthlyExport)
			employeeAdminRoute.GET("/commission/summary", middleware.RequirePermission(authz.AdminMenuEmployeesView), controller.AdminCommissionSummary)
			employeeAdminRoute.GET("/overview/channels", middleware.RequirePermission(authz.AdminMenuBusinessOverviewView), controller.AdminChannelProfitPage)
			employeeAdminRoute.GET("/overview", middleware.RequirePermission(authz.AdminMenuBusinessOverviewView), controller.AdminCommissionOverview)
			employeeAdminRoute.GET("/consumption-cost-ledger", middleware.RequirePermission(authz.AdminMenuBusinessOverviewView), controller.AdminListConsumptionCostLedger)
			employeeAdminRoute.GET("/consumption-cost-ledger/stats", middleware.RequirePermission(authz.AdminMenuBusinessOverviewView), controller.AdminGetConsumptionCostLedgerStats)
			employeeAdminRoute.POST("/consumption-cost-ledger/export", middleware.RequirePermission(authz.AdminMenuBusinessOverviewView), controller.AdminCreateLedgerExport)
			employeeAdminRoute.GET("/consumption-cost-ledger/export/:job_id", middleware.RequirePermission(authz.AdminMenuBusinessOverviewView), controller.AdminGetLedgerExport)
			employeeAdminRoute.GET("/consumption-cost-ledger/export/:job_id/download-url", middleware.RequirePermission(authz.AdminMenuBusinessOverviewView), controller.AdminGetLedgerExportDownloadURL)
			// Fallback log backfill
			employeeAdminRoute.GET("/consumption-cost-ledger/fallback/status", middleware.RequirePermission(authz.AdminMenuBusinessOverviewView), controller.AdminGetFallbackStatus)
			employeeAdminRoute.POST("/consumption-cost-ledger/fallback/backfill", middleware.RequirePermission(authz.AdminMenuBusinessOverviewView), controller.AdminTriggerBackfill)
			employeeAdminRoute.GET("/consumption-cost-ledger/fallback/backfill-result", middleware.RequirePermission(authz.AdminMenuBusinessOverviewView), controller.AdminGetBackfillResult)
			// 阶梯提成等级配置
			employeeAdminRoute.GET("/tiers", middleware.RequirePermission(authz.AdminMenuEmployeesView), controller.AdminListTiers)
			employeeAdminRoute.POST("/tiers", middleware.RequirePermission(authz.AdminMenuEmployeesView), controller.AdminCreateTier)
			employeeAdminRoute.PUT("/tiers/:id", middleware.RequirePermission(authz.AdminMenuEmployeesView), controller.AdminUpdateTier)
			employeeAdminRoute.DELETE("/tiers/:id", middleware.RequirePermission(authz.AdminMenuEmployeesView), controller.AdminDeleteTier)
			employeeAdminRoute.GET("/tiers/logs", middleware.RequirePermission(authz.AdminMenuEmployeesView), controller.AdminListTierLogs)
			employeeAdminRoute.GET("/tiers/reset-config", middleware.RequirePermission(authz.AdminMenuEmployeesView), controller.AdminGetTierResetConfig)
			employeeAdminRoute.POST("/tiers/reset-now", middleware.RequirePermission(authz.AdminMenuEmployeesView), controller.AdminTriggerTierReset)
			employeeAdminRoute.POST("/tiers/switch-period", middleware.RequirePermission(authz.AdminMenuEmployeesView), controller.AdminSwitchCommissionPeriod)
			employeeAdminRoute.POST("/:id/tier", middleware.RequirePermission(authz.AdminMenuEmployeesView), controller.AdminSetEmployeeTier)
			employeeAdminRoute.POST("/:id/performance", middleware.RequirePermission(authz.AdminMenuEmployeesView), controller.AdminAddEmployeePerformance)
			employeeAdminRoute.POST("/performance/:logId/revert", middleware.RequirePermission(authz.AdminMenuEmployeesView), controller.AdminRevertPerformanceAdjustment)
			employeeAdminRoute.GET("/:id/customers", middleware.RequirePermission(authz.AdminMenuEmployeesView), controller.AdminListEmployeeCustomers)
			employeeAdminRoute.POST("/:id/assign-customer", middleware.RequirePermission(authz.AdminMenuEmployeesView), controller.AdminAssignCustomerToEmployee)
			employeeAdminRoute.DELETE("/:id/customer/:user_id", middleware.RequirePermission(authz.AdminMenuEmployeesView), controller.AdminUnassignCustomerFromEmployee)
		}

		systemAdminRoute := apiRouter.Group("/admin/system")
		systemAdminRoute.Use(middleware.AdminAuth())
		{
			systemAdminRoute.GET("/ledger-pipeline/status", middleware.RequirePermission(authz.SystemSettingsView("system-tuning.ledger-pipeline")), controller.AdminGetLedgerPipelineStatus)
			systemAdminRoute.GET("/relay-log-pipeline/status", middleware.RequirePermission(authz.SystemSettingsView("system-tuning.relay-log-pipeline")), controller.AdminGetRelayLogPipelineStatus)
			systemAdminRoute.POST("/relay-log-pipeline/replay", middleware.RequirePermission(authz.SystemSettingsEdit("system-tuning.relay-log-pipeline")), controller.AdminStartRelayLogFallbackReplay)
		}

		// Customer management (admin)
		customerAdminRoute := apiRouter.Group("/admin/customer")
		customerAdminRoute.Use(middleware.AdminAuth(), middleware.RequirePermission(authz.AdminMenuEmployeesView))
		{
			customerAdminRoute.GET("", controller.AdminListCustomers)
			customerAdminRoute.POST("", controller.AdminCreateCustomer)
			customerAdminRoute.GET("/quota-logs", controller.AdminListCustomerQuotaLogs)
			customerAdminRoute.GET("/:id", controller.AdminGetCustomer)
			customerAdminRoute.PUT("/:id", controller.AdminUpdateCustomer)
			customerAdminRoute.PUT("/:id/user", controller.AdminUpdateCustomerUser)
			customerAdminRoute.DELETE("/:id", controller.AdminDeleteCustomer)
		}

		// Channel cost config (admin)
		channelCostRoute := apiRouter.Group("/admin/channel/cost")
		channelCostRoute.Use(middleware.AdminAuth(), middleware.RequirePermission(authz.AdminMenuEmployeesView))
		{
			channelCostRoute.GET("", controller.AdminListChannelCosts)
			channelCostRoute.POST("", controller.AdminUpsertChannelCost)
			channelCostRoute.DELETE("/:channel_id", controller.AdminDeleteChannelCost)
		}

		// Subscription payment callbacks (no auth)
		apiRouter.POST("/subscription/epay/notify", anonymousRequestBodyLimit, controller.SubscriptionEpayNotify)
		apiRouter.GET("/subscription/epay/notify", controller.SubscriptionEpayNotify)
		apiRouter.GET("/subscription/epay/return", controller.SubscriptionEpayReturn)
		apiRouter.POST("/subscription/epay/return", anonymousRequestBodyLimit, controller.SubscriptionEpayReturn)
		// xiugai 添加号池节点功能
		nodePoolRoute := apiRouter.Group("/node-pool")
		nodePoolRoute.Use(middleware.RootAuth())
		{
			nodePoolRoute.GET("/nodes", controller.GetNodePoolNodes)
			nodePoolRoute.GET("/nodes/:node_name/accounts", controller.GetNodePoolAccounts)
			nodePoolRoute.DELETE("/nodes/:node_name", controller.DeleteNodePoolNode)
		}
		// end
		optionRoute := apiRouter.Group("/option")
		optionRoute.Use(middleware.AdminAuth())
		{
			optionRoute.GET("/", middleware.RequireSystemSettingsScope(authz.ActionView), controller.GetOptions)
			optionRoute.PUT("/", middleware.RequireSystemSettingsScope(authz.ActionEdit), controller.UpdateOption)
			optionRoute.PUT("/group", middleware.RequireSystemSettingsScope(authz.ActionEdit), controller.UpdateOptionGroup)
			optionRoute.GET("/group-retry/status", middleware.RequireSystemSettingsScope(authz.ActionView), controller.GetGroupRetryGuardStatus)
			// 错误提示替换：预览不改任何状态，只需查看权限；scope 取自请求体（POST）或查询参数（GET）。
			optionRoute.POST("/relay-error-display/preview", middleware.RequireSystemSettingsScope(authz.ActionView), controller.PreviewRelayErrorDisplay)
			optionRoute.GET("/relay-error-display/presets", middleware.RequireSystemSettingsScope(authz.ActionView), controller.GetRelayErrorDisplayPresets)
			optionRoute.GET("/relay-error-display/status", middleware.RequireSystemSettingsScope(authz.ActionView), controller.GetRelayErrorDisplayStatus)
		}
		optionRootRoute := apiRouter.Group("/option")
		optionRootRoute.Use(middleware.AdminAuth())
		{
			optionRootRoute.GET("/db-pool/stats", middleware.RequirePermission(authz.SystemSettingsView("system-tuning.database-pool")), controller.GetDBPoolRuntimeStatus)
			optionRootRoute.GET("/business-stats-circuit-breaker/status", middleware.RequirePermission(authz.SystemSettingsView("system-tuning.settlement-guard")), controller.GetBusinessStatsCircuitBreakerStatus)
			optionRootRoute.PUT("/passkey/domains", middleware.RequirePermission(authz.SystemSettingsEdit("auth.passkey")), controller.UpdatePasskeyDomains)
			optionRootRoute.POST("/payment_compliance", middleware.RequirePermission(authz.SystemSettingsEdit("billing.quota")), controller.ConfirmPaymentCompliance)
			optionRootRoute.GET("/channel_affinity_cache", middleware.RequirePermission(authz.SystemSettingsView("request-policies.routing")), controller.GetChannelAffinityCacheStats)
			optionRootRoute.DELETE("/channel_affinity_cache", middleware.RequirePermission(authz.SystemSettingsEdit("request-policies.routing")), controller.ClearChannelAffinityCache)
			optionRootRoute.POST("/rest_model_ratio", middleware.RequirePermission(authz.SystemSettingsEdit("billing.model-pricing")), controller.ResetModelRatio)
			optionRootRoute.GET("/waffo-pancake/catalog", middleware.RequirePermission(authz.SystemSettingsView("billing.payment")), controller.ListWaffoPancakeCatalog)
			optionRootRoute.POST("/waffo-pancake/pair", middleware.RequirePermission(authz.SystemSettingsEdit("billing.payment")), controller.CreateWaffoPancakePair)
			optionRootRoute.POST("/waffo-pancake/save", middleware.RequirePermission(authz.SystemSettingsEdit("billing.payment")), controller.SaveWaffoPancake)
			optionRootRoute.POST("/waffo-pancake/subscription-product", middleware.RequirePermission(authz.SystemSettingsEdit("billing.payment")), controller.CreateWaffoPancakeSubscriptionProduct)
			optionRootRoute.GET("/waffo-pancake/subscription-product-options", middleware.RequirePermission(authz.SystemSettingsView("billing.payment")), controller.ListWaffoPancakeSubscriptionProductOptions)
			optionRootRoute.GET("/request_policy", middleware.RequireSystemSettingsScope(authz.ActionView), controller.GetRequestPolicy)
			optionRootRoute.PATCH("/request_policy", middleware.RequireSystemSettingsScope(authz.ActionEdit), controller.UpdateRequestPolicy)
		}

		// Custom OAuth provider management.
		customOAuthRoute := apiRouter.Group("/custom-oauth-provider")
		customOAuthRoute.Use(middleware.AdminAuth())
		{
			customOAuthRoute.POST("/discovery", middleware.RequirePermission(authz.SystemSettingsEdit("auth.custom-oauth")), controller.FetchCustomOAuthDiscovery)
			customOAuthRoute.GET("/", middleware.RequirePermission(authz.SystemSettingsView("auth.custom-oauth")), controller.GetCustomOAuthProviders)
			customOAuthRoute.GET("/:id", middleware.RequirePermission(authz.SystemSettingsView("auth.custom-oauth")), controller.GetCustomOAuthProvider)
			customOAuthRoute.POST("/", middleware.RequirePermission(authz.SystemSettingsEdit("auth.custom-oauth")), controller.CreateCustomOAuthProvider)
			customOAuthRoute.PUT("/:id", middleware.RequirePermission(authz.SystemSettingsEdit("auth.custom-oauth")), controller.UpdateCustomOAuthProvider)
			customOAuthRoute.DELETE("/:id", middleware.RequirePermission(authz.SystemSettingsEdit("auth.custom-oauth")), controller.DeleteCustomOAuthProvider)
		}
		performanceRoute := apiRouter.Group("/performance")
		performanceRoute.Use(middleware.AdminAuth())
		{
			performanceRoute.GET("/stats", middleware.RequirePermission(authz.SystemSettingsView("operations.performance")), controller.GetPerformanceStats)
			performanceRoute.DELETE("/disk_cache", middleware.RequirePermission(authz.SystemSettingsEdit("operations.performance")), controller.ClearDiskCache)
			performanceRoute.POST("/reset_stats", middleware.RequirePermission(authz.SystemSettingsEdit("operations.performance")), controller.ResetPerformanceStats)
			performanceRoute.POST("/gc", middleware.RequirePermission(authz.SystemSettingsEdit("operations.performance")), controller.ForceGC)
			performanceRoute.GET("/logs", middleware.RequirePermission(authz.SystemSettingsView("operations.logs")), controller.GetLogFiles)
			performanceRoute.DELETE("/logs", middleware.RequirePermission(authz.SystemSettingsEdit("operations.logs")), controller.CleanupLogFiles)
		}
		ratioSyncRoute := apiRouter.Group("/ratio_sync")
		ratioSyncRoute.Use(middleware.AdminAuth())
		{
			ratioSyncRoute.GET("/channels", middleware.RequirePermission(authz.SystemSettingsView("billing.model-pricing")), controller.GetSyncableChannels)
			ratioSyncRoute.POST("/fetch", middleware.RequirePermission(authz.SystemSettingsEdit("billing.model-pricing")), controller.FetchUpstreamRatios)
		}
		registerPriceMonitorRoutes(apiRouter, anonymousRequestBodyLimit)
		registerModelPricingRoutes(apiRouter)
		taskPluginRoute := apiRouter.Group("/plugin/task")
		taskPluginRoute.Use(middleware.RootAuth())
		{
			taskPluginRoute.GET("", controller.ListTaskPlugins)
			taskPluginRoute.POST("", controller.UploadTaskPlugin)
			taskPluginRoute.PUT("", controller.UploadTaskPlugin)
			taskPluginRoute.GET("/runtime/status", controller.GetTaskPluginRuntime)
			taskPluginRoute.GET("/marketplace/sources", controller.GetTaskPluginMarketplaceSources)
			taskPluginRoute.PUT("/marketplace/sources", controller.UpdateTaskPluginMarketplaceSources)
			taskPluginRoute.GET("/:key", controller.GetTaskPlugin)
			taskPluginRoute.GET("/:key/icon", controller.GetTaskPluginIcon)
			taskPluginRoute.GET("/:key/versions", controller.GetTaskPluginVersions)
			taskPluginRoute.POST("/:key/activate", controller.ActivateTaskPlugin)
			taskPluginRoute.POST("/:key/status", controller.SetTaskPluginStatus)
			taskPluginRoute.POST("/:key/dryrun", controller.DryRunTaskPlugin)
			taskPluginRoute.DELETE("/:key/versions/:version", controller.DeleteTaskPluginVersion)
		}
		handlePermissionRoute(apiRouter.Group("", middleware.AdminAuth()), http.MethodGet, "/task_plugin_options", authz.TaskPluginBind, controller.GetTaskPluginOptions)
		// Channel editors read the instances to bind them; changing them is
		// plugin management, as installing a plugin is.
		handlePermissionRoute(apiRouter.Group("", middleware.AdminAuth()), http.MethodGet, "/request_plugin/instances", authz.TaskPluginBind, controller.GetRequestPluginInstances)
		requestPluginRoute := apiRouter.Group("/request_plugin")
		requestPluginRoute.Use(middleware.RootAuth())
		{
			requestPluginRoute.PUT("/instances", controller.UpdateRequestPluginInstances)
			requestPluginRoute.POST("/dry_run", controller.DryRunRequestPlugins)
		}
		registerChannelRoutes(apiRouter)
		registerAuthzRoutes(apiRouter)
		tokenRoute := apiRouter.Group("/token")
		tokenRoute.Use(middleware.UserAuth())
		tokenRoute.Use(middleware.TokenOperationAudit())
		{
			tokenRoute.GET("/", controller.GetAllTokens)
			tokenRoute.GET("/search", middleware.SearchRateLimit(), controller.SearchTokens)
			tokenRoute.GET("/auto-groups", controller.GetTokenAutoGroups)
			tokenRoute.GET("/:id", controller.GetToken)
			tokenRoute.POST("/:id/key", middleware.UserCriticalRateLimit(), middleware.DisableCache(), controller.GetTokenKey)
			tokenRoute.POST("/", controller.AddToken)
			tokenRoute.PUT("/", controller.UpdateToken)
			tokenRoute.DELETE("/:id", controller.DeleteToken)
			tokenRoute.POST("/batch", controller.DeleteTokenBatch)
			tokenRoute.POST("/batch/keys", middleware.UserCriticalRateLimit(), middleware.DisableCache(), controller.GetTokenKeysBatch)
		}

		// 分组路由
		groupRoute := apiRouter.Group("/group")
		groupRoute.Use(middleware.UserAuth())
		{
			// 分组近期有消费流量的模型；非管理员只能查自己可用的分组（控制器内校验）。
			groupRoute.GET("/:group/models", controller.GetAvailableModelsByGroup)
		}

		usageRoute := apiRouter.Group("/usage")
		usageRoute.Use(middleware.CORS(), middleware.PublicQueryRateLimit())
		{
			tokenUsageRoute := usageRoute.Group("/token")
			tokenUsageRoute.Use(middleware.TokenAuthReadOnly())
			{
				tokenUsageRoute.GET("/", controller.GetTokenUsage)
			}
		}

		redemptionRoute := apiRouter.Group("/redemption")
		redemptionRoute.Use(middleware.AdminAuth(), middleware.RequirePermission(authz.AdminMenuRedemptionCodesView))
		{
			redemptionRoute.GET("/", controller.GetAllRedemptions)
			redemptionRoute.GET("/search", controller.SearchRedemptions)
			redemptionRoute.GET("/:id", controller.GetRedemption)
			redemptionRoute.POST("/", controller.AddRedemption)
			redemptionRoute.POST("/batch", controller.DeleteRedemptionBatch)
			redemptionRoute.PUT("/", controller.UpdateRedemption)
			redemptionRoute.DELETE("/invalid", controller.DeleteInvalidRedemption)
			redemptionRoute.DELETE("/:id", controller.DeleteRedemption)
		}
		handlePermissionRoute(apiRouter.Group("", middleware.DisableCache(), middleware.AdminAuth()), http.MethodGet, "/audit", authz.AuditRead, controller.GetAuditLogs)
		apiRouter.GET("/audit/self", middleware.DisableCache(), middleware.UserAuth(), controller.GetAuditLogs)
		selfSecurityAudit := apiRouter.Group("/audit/self/security", middleware.DisableCache(), middleware.UserAuth())
		selfSecurityAudit.GET("/alerts", controller.GetSelfSecurityAlerts)
		selfSecurityAudit.GET("/alerts/:id", controller.GetSelfSecurityAlert)
		selfSecurityAudit.GET("/unread-count", controller.GetSelfSecurityUnreadCount)
		auditExport := apiRouter.Group("/audit/export/jobs", middleware.DisableCache(), middleware.AdminAuth(), middleware.RequirePermission(authz.AuditExport), controller.AuditExportScope(false))
		handlePermissionRoute(auditExport, http.MethodPost, "", authz.AuditRead, controller.CreateAuditLogExportJob)
		handlePermissionRoute(auditExport, http.MethodGet, "", authz.AuditRead, controller.GetLogExportJobs)
		handlePermissionRoute(auditExport, http.MethodGet, "/:job_id", authz.AuditRead, controller.GetLogExportJob)
		handlePermissionRoute(auditExport, http.MethodDelete, "/:job_id", authz.AuditRead, controller.DeleteLogExportJob)
		handlePermissionRoute(auditExport, http.MethodGet, "/:job_id/download-url", authz.AuditRead, controller.GetLogExportDownloadURL)
		selfAuditExport := apiRouter.Group("/audit/self/export/jobs", middleware.DisableCache(), middleware.UserAuth(), controller.AuditExportScope(true))
		selfAuditExport.POST("", middleware.LogExportRateLimit(), controller.CreateAuditLogExportJob)
		selfAuditExport.GET("", controller.GetLogExportJobs)
		selfAuditExport.GET("/:job_id", controller.GetLogExportJob)
		selfAuditExport.DELETE("/:job_id", controller.DeleteLogExportJob)
		selfAuditExport.GET("/:job_id/download-url", controller.GetLogExportDownloadURL)
		handlePermissionRoute(apiRouter.Group("", middleware.DisableCache(), middleware.AdminAuth()), http.MethodGet, "/audit/routes", authz.AuditRead, controller.GetAuditRoutes)
		apiRouter.GET("/audit/self/routes", middleware.DisableCache(), middleware.UserAuth(), controller.GetAuditRoutes)
		securityAudit := apiRouter.Group("/audit/security", middleware.DisableCache(), middleware.AdminAuth(), middleware.RequirePermission(authz.AuditRead), middleware.RequirePermission(authz.AuditSecurityRead))
		securityAudit.GET("/alerts", controller.GetSecurityAlerts)
		securityAudit.GET("/pending-count", controller.GetSecurityPendingCount)
		securityAudit.GET("/alerts/export", middleware.RequirePermission(authz.AuditSecurityExport), controller.ExportSecurityAlerts)
		securityAudit.GET("/alerts/:id", controller.GetSecurityAlert)
		securityAudit.DELETE("/alerts/:id", middleware.RequirePermission(authz.AuditSecurityDelete), controller.DeleteSecurityAlert)
		securityAudit.POST("/alerts/cleanup", middleware.RequirePermission(authz.AuditSecurityDelete), controller.CleanupSecurityAlerts)
		securityAudit.GET("/alerts/:id/relations", controller.GetSecurityAlertRelations)
		securityAudit.POST("/alerts/:id/actions", middleware.RequirePermission(authz.AuditSecurityManage), controller.ActOnSecurityAlert)
		securityAudit.POST("/alerts/:id/responses", middleware.RequirePermission(authz.AuditSecurityManage), middleware.RequirePermission(authz.AdminMenuUsersView), controller.RespondToSecurityAlert)
		securityAudit.POST("/alerts/:id/archive", middleware.RequirePermission(authz.AuditSecurityManage), controller.ArchiveSecurityAlert)
		securityAudit.GET("/assignees", middleware.RequirePermission(authz.AuditSecurityManage), controller.GetSecurityAssignees)
		securityAudit.GET("/ip-markers", controller.GetAuditIPMarkers)
		securityAudit.GET("/ip-records", controller.GetAuditIPRecords)
		securityAudit.GET("/ip-reasons", controller.GetAuditIPReasons)
		securityAudit.GET("/summary", controller.GetSecuritySummary)
		securityAudit.GET("/health", middleware.RootAuth(), controller.GetSecurityHealth)
		logRoute := apiRouter.Group("/log")
		// 前端请求的是 /api/log（无尾斜杠）。只注册 "/" 会让 Gin 回 301 再重定向到
		// "/api/log/"，每次列表都白付一个 RTT。两条路径注册到同一 handler 消除重定向。
		logRoute.GET("", middleware.AdminAuth(), controller.GetAllLogs)
		logRoute.GET("/", middleware.AdminAuth(), controller.GetAllLogs)
		logRoute.GET("/stat", middleware.AdminAuth(), controller.GetLogsStat)
		logRoute.GET("/self/stat", middleware.UserAuth(), controller.GetLogsSelfStat)
		logRoute.GET("/employee/stat", middleware.UserAuth(), controller.GetEmployeeCustomerLogsStat)
		logRoute.GET("/channel_affinity_usage_cache", middleware.AdminAuth(), middleware.RequirePermission(authz.SystemSettingsView("request-policies.routing")), controller.GetChannelAffinityUsageCacheStats)
		logRoute.GET("/search", middleware.AdminAuth(), controller.SearchAllLogs)
		logRoute.GET("/self", middleware.UserAuth(), controller.GetUserLogs)
		logRoute.GET("/employee", middleware.UserAuth(), controller.GetEmployeeCustomerLogs)
		logRoute.GET("/self/search", middleware.UserAuth(), middleware.SearchRateLimit(), controller.SearchUserLogs)

		// 渠道上游日志查询（管理员专属）：必须注册在下方 logRoute.Use(PublicQueryRateLimit)
		// 之前，避免误挂公开查询限流、脱离管理员频控语义。
		logRoute.POST("/upstream/query", middleware.AdminAuth(), controller.QueryUpstreamLog)
		logRoute.GET("/upstream/channels", middleware.AdminAuth(), controller.GetUpstreamLogChannels)
		// 原始上游响应、底层原因和用量证据仅经 RootAuth 专用详情端点读取。
		logRoute.GET("/claude-diagnostic", middleware.RootAuth(), controller.GetStreamDiagnostic)

		// 后台导出（管理员专属）：任务化、分片、断点续传。
		// 普通用户通过 /log/self/export/jobs 创建受限的后台任务。
		logExportRoute := apiRouter.Group("/log/export")
		logExportRoute.Use(middleware.AdminAuth(), controller.UsageExportScope(false))
		{
			logExportRoute.GET("/columns", controller.GetLogExportColumns)
			logExportRoute.GET("/options", controller.GetLogExportFilterOptions)
			logExportRoute.GET("/estimate", controller.GetLogExportEstimate)
			logExportRoute.GET("/templates", controller.GetLogExportTemplates)
			logExportRoute.POST("/templates", controller.CreateLogExportTemplate)
			logExportRoute.PUT("/templates/:id", controller.UpdateLogExportTemplate)
			logExportRoute.DELETE("/templates/:id", controller.DeleteLogExportTemplate)
			logExportRoute.GET("/jobs", controller.GetLogExportJobs)
			logExportRoute.POST("/jobs", controller.CreateLogExportJob)
			logExportRoute.GET("/jobs/:job_id", controller.GetLogExportJob)
			logExportRoute.DELETE("/jobs/:job_id", controller.DeleteLogExportJob)
			logExportRoute.GET("/jobs/:job_id/download-url", controller.GetLogExportDownloadURL)
		}

		selfExportRoute := apiRouter.Group("/log/self/export/jobs")
		selfExportRoute.Use(middleware.UserAuth(), controller.UsageExportScope(true))
		{
			selfExportRoute.POST("", middleware.LogExportRateLimit(), controller.CreateSelfLogExportJob)
			selfExportRoute.GET("", controller.GetLogExportJobs)
			selfExportRoute.GET("/:job_id", controller.GetLogExportJob)
			selfExportRoute.DELETE("/:job_id", controller.DeleteLogExportJob)
			selfExportRoute.GET("/:job_id/download-url", controller.GetLogExportDownloadURL)
		}

		employeeExportAdmin := apiRouter.Group("/admin/employee-export")
		employeeExportAdmin.Use(middleware.AdminAuth(), middleware.RequirePermission(authz.AdminMenuEmployeesView))
		employeeExportAdmin.GET("/columns", controller.GetEmployeeExportColumns)
		employeeExportAdmin.GET("/templates", controller.AdminEmployeeExportTemplates)
		employeeExportAdmin.GET("/templates/:id", controller.AdminEmployeeExportTemplates)
		employeeExportAdmin.POST("/templates", controller.AdminEmployeeExportTemplates)
		employeeExportAdmin.PUT("/templates/:id", controller.AdminEmployeeExportTemplates)
		employeeExportAdmin.DELETE("/templates/:id", controller.AdminEmployeeExportTemplates)

		employeeExport := apiRouter.Group("/user/employee/export")
		employeeExport.Use(middleware.UserAuth())
		employeeExport.GET("/capabilities", controller.EmployeeExportCapabilities)
		employeeExport.Use(controller.EmployeeExportGuard)
		employeeExport.GET("/options", controller.GetLogExportFilterOptions)
		employeeExport.POST("/estimate", controller.EmployeeExportEstimate)
		employeeExport.POST("/jobs", controller.EmployeeCreateExport)
		employeeExport.GET("/jobs", controller.GetLogExportJobs)
		employeeExport.GET("/jobs/:job_id", controller.GetLogExportJob)
		employeeExport.DELETE("/jobs/:job_id", controller.DeleteLogExportJob)
		employeeExport.GET("/jobs/:job_id/download-url", controller.GetLogExportDownloadURL)

		// 请求日志（下游请求体/请求头 与 返回头/返回体）：菜单可见性由
		// admin_menu.request_logs 控制，默认对普通管理员关闭，由 root 按人授予。
		registerRequestLogRoutes(apiRouter)
		systemTaskRoute := apiRouter.Group("/system-task")
		cleanupRoute := apiRouter.Group("/data-cleanup")
		cleanupRoute.Use(middleware.AdminAuth())
		cleanupRoute.POST("/preview", controller.PreviewDataCleanup)
		cleanupRoute.POST("", controller.CreateDataCleanup)
		cleanupRoute.GET("", controller.GetDataCleanup)
		systemTaskRoute.Use(middleware.AdminAuth())
		{
			systemTaskRoute.POST("/log-cleanup", middleware.RequirePermission(authz.SystemSettingsEdit("operations.logs")), controller.CreateLogCleanupSystemTask)
			systemTaskRoute.GET("/list", middleware.RequirePermission(authz.SystemSettingsView("operations.logs")), controller.ListSystemTasks)
			systemTaskRoute.GET("/current", middleware.RequirePermission(authz.SystemSettingsView("operations.logs")), controller.GetCurrentSystemTask)
			systemTaskRoute.GET("/:task_id", middleware.RequirePermission(authz.SystemSettingsView("operations.logs")), controller.GetSystemTask)
			systemTaskRoute.DELETE("/history", middleware.RequirePermission(authz.SystemSettingsEdit("operations.logs")), controller.DeleteSystemTaskHistory)
		}

		// 系统信息：菜单可见性由 admin_menu.system_info 控制，默认对普通管理员关闭；
		// pprof 剖析数据仍始终只对 root 开放（见 registerSystemInfoRoutes）。
		registerSystemInfoRoutes(apiRouter)

		quotaExport := apiRouter.Group("/data/quota/export/jobs", middleware.DisableCache(), middleware.AdminAuth(), controller.QuotaExportScope())
		quotaExport.POST("", controller.CreateQuotaExportJob)
		quotaExport.GET("", controller.GetLogExportJobs)
		quotaExport.GET("/:job_id", controller.GetLogExportJob)
		quotaExport.DELETE("/:job_id", controller.DeleteLogExportJob)
		quotaExport.GET("/:job_id/download-url", controller.GetLogExportDownloadURL)

		dataRoute := apiRouter.Group("/data")
		dataRoute.GET("/perf-metrics/summary", middleware.DisableCache(), middleware.AdminAuth(), controller.GetDashboardPerfMetricsSummary)
		dataRoute.GET("/", middleware.AdminAuth(), controller.GetAllQuotaDates)
		dataRoute.GET("/users", middleware.AdminAuth(), controller.GetQuotaDatesByUser)
		dataRoute.GET("/self", middleware.UserAuth(), controller.GetUserQuotaDates)
		dataRoute.GET("/flow", middleware.AdminAuth(), controller.GetAllFlowQuotaDates)
		dataRoute.GET("/flow/self", middleware.UserAuth(), controller.GetUserFlowQuotaDates)

		logRoute.Use(middleware.CORS(), middleware.PublicQueryRateLimit())
		{
			logRoute.GET("/token", middleware.TokenAuthReadOnly(), controller.GetLogByKey)
		}
		groupAdminRoute := apiRouter.Group("/group")
		groupAdminRoute.Use(middleware.AdminAuth())
		{
			groupAdminRoute.GET("/", controller.GetGroups)
		}

		prefillGroupRoute := apiRouter.Group("/prefill_group")
		prefillGroupRoute.Use(middleware.AdminAuth(), middleware.RequirePermission(authz.AdminMenuModelsView))
		{
			prefillGroupRoute.GET("/", controller.GetPrefillGroups)
			prefillGroupRoute.POST("/", controller.CreatePrefillGroup)
			prefillGroupRoute.PUT("/", controller.UpdatePrefillGroup)
			prefillGroupRoute.DELETE("/:id", controller.DeletePrefillGroup)
		}

		mjRoute := apiRouter.Group("/mj")
		mjRoute.GET("/self", middleware.UserAuth(), controller.GetUserMidjourney)
		mjRoute.GET("/", middleware.AdminAuth(), controller.GetAllMidjourney)

		taskRoute := apiRouter.Group("/task")
		{
			taskRoute.GET("/self", middleware.UserAuth(), controller.GetUserTask)
			taskRoute.GET("", middleware.AdminAuth(), controller.GetAllTask)
			taskRoute.GET("/:task_id/artifacts", middleware.UserAuth(), controller.GetDashboardTaskArtifacts)
		}

		vendorRoute := apiRouter.Group("/vendors")
		vendorRoute.Use(middleware.AdminAuth(), middleware.RequirePermission(authz.AdminMenuModelsView))
		{
			vendorRoute.POST("/operations/preview", controller.PreviewVendorOperation)
			vendorRoute.POST("/operations", controller.ApplyVendorOperation)
			vendorRoute.GET("/", controller.GetAllVendors)
			vendorRoute.GET("/search", controller.SearchVendors)
			vendorRoute.GET("/:id", controller.GetVendorMeta)
			vendorRoute.POST("/", controller.CreateVendorMeta)
			vendorRoute.PUT("/", controller.UpdateVendorMeta)
			vendorRoute.DELETE("/:id", controller.DeleteVendorMeta)
		}

		modelsRoute := apiRouter.Group("/models")
		modelsRoute.Use(middleware.AdminAuth(), middleware.RequirePermission(authz.AdminMenuModelsView))
		{
			modelsRoute.GET("/sync_upstream/preview", controller.SyncUpstreamPreview)
			modelsRoute.POST("/sync_upstream", controller.SyncUpstreamModels)
			modelsRoute.POST("/delete", controller.BatchDeleteModelMeta)
			modelsRoute.GET("/missing", controller.GetMissingModels)
			modelsRoute.GET("/square_usage", controller.GetModelSquareUsage)
			modelsRoute.GET("/", controller.GetAllModelsMeta)
			modelsRoute.GET("/search", controller.SearchModelsMeta)
			modelsRoute.GET("/:id", controller.GetModelMeta)
			modelsRoute.POST("/", controller.CreateModelMeta)
			modelsRoute.PUT("/", controller.UpdateModelMeta)
			modelsRoute.DELETE("/:id", controller.DeleteModelMeta)
		}

		// Deployments (model deployment management)
		deploymentSettingsRoute := apiRouter.Group("/deployments")
		deploymentSettingsRoute.Use(middleware.AdminAuth())
		{
			deploymentSettingsRoute.GET("/settings", middleware.RequirePermission(authz.SystemSettingsView("models.model-deployment")), controller.GetModelDeploymentSettings)
			deploymentSettingsRoute.POST("/settings/test-connection", middleware.RequirePermission(authz.SystemSettingsEdit("models.model-deployment")), controller.TestIoNetConnection)
		}
		deploymentsRoute := apiRouter.Group("/deployments")
		deploymentsRoute.Use(middleware.AdminAuth(), middleware.RequirePermission(authz.AdminMenuModelsView))
		{
			deploymentsRoute.GET("/", controller.GetAllDeployments)
			deploymentsRoute.GET("/search", controller.SearchDeployments)
			deploymentsRoute.POST("/test-connection", controller.TestIoNetConnection)
			deploymentsRoute.GET("/hardware-types", controller.GetHardwareTypes)
			deploymentsRoute.GET("/locations", controller.GetLocations)
			deploymentsRoute.GET("/available-replicas", controller.GetAvailableReplicas)
			deploymentsRoute.POST("/price-estimation", controller.GetPriceEstimation)
			deploymentsRoute.GET("/check-name", controller.CheckClusterNameAvailability)
			deploymentsRoute.POST("/", controller.CreateDeployment)
			deploymentsRoute.GET("/:id", controller.GetDeployment)
			deploymentsRoute.GET("/:id/logs", controller.GetDeploymentLogs)
			deploymentsRoute.GET("/:id/containers", controller.ListDeploymentContainers)
			deploymentsRoute.GET("/:id/containers/:container_id", controller.GetContainerDetails)
			deploymentsRoute.PUT("/:id", controller.UpdateDeployment)
			deploymentsRoute.PUT("/:id/name", controller.UpdateDeploymentName)
			deploymentsRoute.POST("/:id/extend", controller.ExtendDeployment)
			deploymentsRoute.DELETE("/:id", controller.DeleteDeployment)
		}

	}
}
