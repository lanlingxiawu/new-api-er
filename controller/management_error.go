package controller

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
)

// writeManagementError returns explicit user-facing messages and keeps unexpected
// storage, encoding and plugin failures inside the server.
func writeManagementError(c *gin.Context, operation string, err error) {
	var message *common.Message
	if errors.As(err, &message) {
		common.ApiError(c, message)
		return
	}
	logger.LogError(c, fmt.Sprintf("%s: %v", operation, model.SanitizeDBError(err)))
	common.ApiErrorStatus(c, http.StatusInternalServerError, common.NewMessage("Please try again later."), gin.H{"message": i18n.T(c, i18n.MsgRetryLater)})
}
