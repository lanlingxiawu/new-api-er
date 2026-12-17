package router

import (
	"net/http"
	"path"

	"github.com/QuantumNous/new-api/controller"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/service/authz"
	"github.com/gin-gonic/gin"
)

type permissionRoute struct {
	method     string
	path       string
	permission authz.Permission
	handler    gin.HandlerFunc
}

// handlePermissionRoute registers a Casbin-guarded route and declares the same
// permission as the access token scope that route requires.
func handlePermissionRoute(group *gin.RouterGroup, method, relativePath string, permission authz.Permission, handlers ...gin.HandlerFunc) {
	middleware.DeclareAccessTokenPermissionRoute(method, joinPaths(group.BasePath(), relativePath), permission)
	group.Handle(method, relativePath, append([]gin.HandlerFunc{middleware.RequirePermission(permission)}, handlers...)...)
}

// joinPaths matches gin's route path joining, which keeps a trailing slash
// from the relative path, so declared keys equal c.FullPath().
func joinPaths(absolutePath, relativePath string) string {
	if relativePath == "" {
		return absolutePath
	}
	finalPath := path.Join(absolutePath, relativePath)
	if relativePath[len(relativePath)-1] == '/' && finalPath[len(finalPath)-1] != '/' {
		return finalPath + "/"
	}
	return finalPath
}

func registerChannelRoutes(apiRouter *gin.RouterGroup) {
	channelRoute := apiRouter.Group("/channel")
	channelRoute.Use(middleware.AdminAuth(), middleware.RequirePermission(authz.AdminMenuChannelsView), controller.AdminTokenChannelRequest)

	channelRoute.POST("/:id/key",
		middleware.RootAuth(),
		middleware.UserCriticalRateLimit(),
		middleware.DisableCache(),
		middleware.SecureVerificationRequired(),
		controller.GetChannelKey,
	)

	for _, route := range channelSessionPermissionRoutes {
		channelRoute.Handle(route.method, route.path, middleware.RequirePermission(route.permission), route.handler)
	}

	for _, route := range channelPermissionRoutes {
		if route.path == "/exclusion-options" {
			handlePermissionRoute(channelRoute, route.method, route.path, route.permission, middleware.SearchRateLimit(), route.handler)
			continue
		}
		handlePermissionRoute(channelRoute, route.method, route.path, route.permission, route.handler)
	}

	// Authenticity detection (Veridrop) is its own admin menu, grantable
	// independently of general channel management, so it gets its own
	// group instead of inheriting AdminMenuChannelsView above.
	veridropRoute := apiRouter.Group("/channel/veridrop")
	veridropRoute.Use(middleware.AdminAuth())
	for _, route := range veridropChannelPermissionRoutes {
		veridropRoute.Handle(route.method, route.path,
			middleware.RequirePermission(route.permission),
			route.handler,
		)
	}
}

var veridropChannelPermissionRoutes = []permissionRoute{
	{method: http.MethodPost, path: "/detect", permission: authz.AdminMenuVeridropDetectionEdit, handler: controller.StartChannelVeridropDetection},
	{method: http.MethodPost, path: "/detect_manual", permission: authz.AdminMenuVeridropDetectionEdit, handler: controller.StartManualChannelVeridropDetection},
	{method: http.MethodPost, path: "/detect_enabled", permission: authz.AdminMenuVeridropDetectionEdit, handler: controller.StartEnabledChannelsVeridropDetection},
	{method: http.MethodPost, path: "/detect_batch", permission: authz.AdminMenuVeridropDetectionEdit, handler: controller.StartChannelsVeridropDetection},
	{method: http.MethodPost, path: "/manual_models", permission: authz.AdminMenuVeridropDetectionEdit, handler: controller.FetchVeridropManualModels},
	{method: http.MethodGet, path: "/targets", permission: authz.AdminMenuVeridropDetectionView, handler: controller.ListChannelVeridropDetectionTargets},
	{method: http.MethodGet, path: "/results", permission: authz.AdminMenuVeridropDetectionView, handler: controller.ListChannelVeridropDetectionResults},
	{method: http.MethodGet, path: "/tasks", permission: authz.AdminMenuVeridropDetectionView, handler: controller.ListVeridropSystemTasks},
	{method: http.MethodPost, path: "/results/cleanup", permission: authz.AdminMenuVeridropDetectionEdit, handler: controller.StartChannelVeridropDetectionCleanup},
	{method: http.MethodGet, path: "/results/:id", permission: authz.AdminMenuVeridropDetectionView, handler: controller.GetChannelVeridropDetectionResult},
}

var channelSessionPermissionRoutes = []permissionRoute{
	{method: http.MethodPut, path: "/:id/cost_monitor", permission: authz.ChannelSensitiveWrite, handler: controller.UpdateChannelCostMonitor},
	{method: http.MethodPost, path: "/:id/cost_monitor/confirm", permission: authz.ChannelSensitiveWrite, handler: controller.ConfirmChannelCostMonitor},
	{method: http.MethodPost, path: "/:id/cost_monitor/unlock", permission: authz.ChannelSensitiveWrite, handler: controller.UnlockChannelCostMonitor},
	{method: http.MethodPost, path: "/:id/plugin_login", permission: authz.ChannelSensitiveWrite, handler: controller.StartPluginLogin},
	{method: http.MethodPost, path: "/:id/plugin_login/continue", permission: authz.ChannelSensitiveWrite, handler: controller.ContinuePluginLogin},
	{method: http.MethodPost, path: "/plugin_login/callback", permission: authz.ChannelSensitiveWrite, handler: controller.CompletePluginLoginCallback},
}

var channelPermissionRoutes = []permissionRoute{
	{method: http.MethodGet, path: "/exclusion-options", permission: authz.ChannelRead, handler: controller.UserChannelExclusionOptions},
	{method: http.MethodGet, path: "/priority/order", permission: authz.ChannelRead, handler: controller.GetChannelPriorityOrder},
	{method: http.MethodPost, path: "/priority/reorder", permission: authz.ChannelWrite, handler: controller.ReorderChannelPriority},
	{method: http.MethodGet, path: "/", permission: authz.ChannelRead, handler: controller.GetAllChannels},
	{method: http.MethodGet, path: "/search", permission: authz.ChannelRead, handler: controller.SearchChannels},
	{method: http.MethodGet, path: "/models", permission: authz.ChannelRead, handler: controller.ChannelListModels},
	{method: http.MethodGet, path: "/default_base_urls", permission: authz.ChannelRead, handler: controller.GetChannelDefaultBaseURLs},
	{method: http.MethodGet, path: "/models_enabled", permission: authz.ChannelRead, handler: controller.EnabledListModels},
	{method: http.MethodGet, path: "/ops", permission: authz.ChannelRead, handler: controller.GetChannelOps},
	{method: http.MethodGet, path: "/:id", permission: authz.ChannelRead, handler: controller.GetChannel},
	{method: http.MethodGet, path: "/:id/cost_monitor", permission: authz.ChannelRead, handler: controller.GetChannelCostMonitor},
	{method: http.MethodGet, path: "/test", permission: authz.ChannelOperate, handler: controller.TestAllChannels},
	{method: http.MethodGet, path: "/test/:id", permission: authz.ChannelOperate, handler: controller.TestChannel},
	{method: http.MethodGet, path: "/update_balance", permission: authz.ChannelOperate, handler: controller.UpdateAllChannelsBalance},
	{method: http.MethodGet, path: "/update_balance/:id", permission: authz.ChannelOperate, handler: controller.UpdateChannelBalance},
	{method: http.MethodPost, path: "/:id/account-balance", permission: authz.ChannelOperate, handler: controller.UpdateChannelAccountBalance},
	{method: http.MethodGet, path: "/update_balance/task/:task_id", permission: authz.ChannelOperate, handler: controller.GetChannelBalanceTask},
	{method: http.MethodPost, path: "/", permission: authz.ChannelSensitiveWrite, handler: controller.AddChannel},
	{method: http.MethodPut, path: "/", permission: authz.ChannelWrite, handler: controller.UpdateChannel},
	{method: http.MethodPost, path: "/status/batch", permission: authz.ChannelOperate, handler: controller.BatchUpdateChannelStatus},
	{method: http.MethodPost, path: "/:id/status", permission: authz.ChannelOperate, handler: controller.UpdateChannelStatus},
	{method: http.MethodDelete, path: "/disabled", permission: authz.ChannelSensitiveWrite, handler: controller.DeleteDisabledChannel},
	{method: http.MethodPost, path: "/tag/disabled", permission: authz.ChannelOperate, handler: controller.DisableTagChannels},
	{method: http.MethodPost, path: "/tag/enabled", permission: authz.ChannelOperate, handler: controller.EnableTagChannels},
	{method: http.MethodPut, path: "/tag", permission: authz.ChannelWrite, handler: controller.EditTagChannels},
	{method: http.MethodDelete, path: "/:id", permission: authz.ChannelSensitiveWrite, handler: controller.DeleteChannel},
	{method: http.MethodPost, path: "/batch", permission: authz.ChannelSensitiveWrite, handler: controller.DeleteChannelBatch},
	{method: http.MethodPost, path: "/fix", permission: authz.ChannelOperate, handler: controller.FixChannelsAbilities},
	{method: http.MethodGet, path: "/fetch_models/:id", permission: authz.ChannelOperate, handler: controller.FetchUpstreamModels},
	{method: http.MethodGet, path: "/:id/vllm/status", permission: authz.ChannelRead, handler: controller.GetVLLMChannelStatus},
	{method: http.MethodGet, path: "/:id/sglang/status", permission: authz.ChannelRead, handler: controller.GetSGLangChannelStatus},
	{method: http.MethodPost, path: "/fetch_models", permission: authz.ChannelSensitiveWrite, handler: controller.FetchModels},
	{method: http.MethodPost, path: "/:id/codex/refresh", permission: authz.ChannelSensitiveWrite, handler: controller.RefreshCodexChannelCredential},
	{method: http.MethodGet, path: "/:id/plugin_credentials", permission: authz.ChannelRead, handler: controller.GetPluginCredentials},
	{method: http.MethodGet, path: "/:id/codex/usage", permission: authz.ChannelRead, handler: controller.GetCodexChannelUsage},
	{method: http.MethodGet, path: "/:id/codex/usage/reset-credits", permission: authz.ChannelRead, handler: controller.GetCodexChannelRateLimitResetCredits},
	{method: http.MethodPost, path: "/:id/codex/usage/reset", permission: authz.ChannelOperate, handler: controller.ResetCodexChannelUsage},
	{method: http.MethodPost, path: "/ollama/pull", permission: authz.ChannelSensitiveWrite, handler: controller.OllamaPullModel},
	{method: http.MethodPost, path: "/ollama/pull/stream", permission: authz.ChannelSensitiveWrite, handler: controller.OllamaPullModelStream},
	{method: http.MethodDelete, path: "/ollama/delete", permission: authz.ChannelSensitiveWrite, handler: controller.OllamaDeleteModel},
	{method: http.MethodGet, path: "/ollama/version/:id", permission: authz.ChannelSensitiveWrite, handler: controller.OllamaVersion},
	{method: http.MethodPost, path: "/batch/tag", permission: authz.ChannelWrite, handler: controller.BatchSetChannelTag},
	// 每日金额上限属于金额管控，与单渠道编辑该字段的门槛一致，要求 ChannelSensitiveWrite。
	{method: http.MethodPost, path: "/batch/daily_limit", permission: authz.ChannelSensitiveWrite, handler: controller.BatchUpdateChannelDailyLimit},
	{method: http.MethodGet, path: "/tag/models", permission: authz.ChannelRead, handler: controller.GetTagModels},
	{method: http.MethodPost, path: "/copy/:id", permission: authz.ChannelSensitiveWrite, handler: controller.CopyChannel},
	{method: http.MethodPost, path: "/multi_key/manage", permission: authz.ChannelOperate, handler: controller.ManageMultiKeys},
	{method: http.MethodPost, path: "/upstream_updates/apply", permission: authz.ChannelWrite, handler: controller.ApplyChannelUpstreamModelUpdates},
	{method: http.MethodPost, path: "/upstream_updates/apply_all", permission: authz.ChannelWrite, handler: controller.ApplyAllChannelUpstreamModelUpdates},
	{method: http.MethodPost, path: "/upstream_updates/detect", permission: authz.ChannelOperate, handler: controller.DetectChannelUpstreamModelUpdates},
	{method: http.MethodPost, path: "/upstream_updates/detect_all", permission: authz.ChannelOperate, handler: controller.DetectAllChannelUpstreamModelUpdates},
}
