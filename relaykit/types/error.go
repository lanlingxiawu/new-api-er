package types

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	kitutil "github.com/QuantumNous/new-api/relaykit/relayconvert/kitutil"
)

type OpenAIError struct {
	Message  string          `json:"message"`
	Type     string          `json:"type"`
	Param    string          `json:"param"`
	Code     any             `json:"code"`
	Metadata json.RawMessage `json:"metadata,omitempty"`
}

type ClaudeError struct {
	Type    string `json:"type,omitempty"`
	Message string `json:"message,omitempty"`
}

// GeminiError is a Google RPC Status carried as GenerateContentResponse.error.
// Code is the HTTP status number; Gemini clients require that field to be a number.
type GeminiError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Status  string `json:"status"`
}

type ErrorType string

const (
	ErrorTypeNewAPIError     ErrorType = "new_api_error"
	ErrorTypeOpenAIError     ErrorType = "openai_error"
	ErrorTypeClaudeError     ErrorType = "claude_error"
	ErrorTypeMidjourneyError ErrorType = "midjourney_error"
	ErrorTypeGeminiError     ErrorType = "gemini_error"
	ErrorTypeRerankError     ErrorType = "rerank_error"
	ErrorTypeUpstreamError   ErrorType = "upstream_error"
)

type ErrorCode string

const (
	ErrorCodeInvalidRequest         ErrorCode = "invalid_request"
	ErrorCodeSensitiveWordsDetected ErrorCode = "sensitive_words_detected"
	ErrorCodeRequestRejected        ErrorCode = "request_rejected"
	ErrorCodeRequestPluginFailed    ErrorCode = "request_plugin_failed"
	ErrorCodeResponseRejected       ErrorCode = "response_rejected"
	ErrorCodeViolationFeeGrokCSAM   ErrorCode = "violation_fee.grok.csam"

	// NEXAXIS API error
	ErrorCodeCountTokenFailed   ErrorCode = "count_token_failed"
	ErrorCodeModelPriceError    ErrorCode = "model_price_error"
	ErrorCodeInvalidApiType     ErrorCode = "invalid_api_type"
	ErrorCodeJsonMarshalFailed  ErrorCode = "json_marshal_failed"
	ErrorCodeDoRequestFailed    ErrorCode = "do_request_failed"
	ErrorCodeRelayTimeout       ErrorCode = "relay_timeout"
	ErrorCodeGetChannelFailed   ErrorCode = "get_channel_failed"
	ErrorCodeGenRelayInfoFailed ErrorCode = "gen_relay_info_failed"

	// channel error
	ErrorCodeChannelNoAvailableKey        ErrorCode = "channel:no_available_key"
	ErrorCodeChannelParamOverrideInvalid  ErrorCode = "channel:param_override_invalid"
	ErrorCodeChannelHeaderOverrideInvalid ErrorCode = "channel:header_override_invalid"
	ErrorCodeChannelModelMappedError      ErrorCode = "channel:model_mapped_error"
	ErrorCodeChannelAwsClientError        ErrorCode = "channel:aws_client_error"
	ErrorCodeChannelInvalidKey            ErrorCode = "channel:invalid_key"
	ErrorCodeChannelResponseTimeExceeded  ErrorCode = "channel:response_time_exceeded"

	// client request error
	ErrorCodeReadRequestBodyFailed ErrorCode = "read_request_body_failed"
	ErrorCodeConvertRequestFailed  ErrorCode = "convert_request_failed"
	ErrorCodeAccessDenied          ErrorCode = "access_denied"

	// request error
	ErrorCodeBadRequestBody ErrorCode = "bad_request_body"

	// response error
	ErrorCodeReadResponseBodyFailed ErrorCode = "read_response_body_failed"
	ErrorCodeBadResponseStatusCode  ErrorCode = "bad_response_status_code"
	ErrorCodeBadResponse            ErrorCode = "bad_response"
	ErrorCodeBadResponseBody        ErrorCode = "bad_response_body"
	ErrorCodeEmptyResponse          ErrorCode = "empty_response"
	ErrorCodeAwsInvokeError         ErrorCode = "aws_invoke_error"
	ErrorCodeModelNotFound          ErrorCode = "model_not_found"
	ErrorCodePromptBlocked          ErrorCode = "prompt_blocked"

	// sql error
	ErrorCodeQueryDataError  ErrorCode = "query_data_error"
	ErrorCodeUpdateDataError ErrorCode = "update_data_error"

	// quota error
	ErrorCodeInsufficientUserQuota      ErrorCode = "insufficient_user_quota"
	ErrorCodePreConsumeTokenQuotaFailed ErrorCode = "pre_consume_token_quota_failed"
)

type NewAPIError struct {
	Err            error
	RelayError     any
	skipRetry      bool
	recordErrorLog *bool
	errorType      ErrorType
	errorCode      ErrorCode
	StatusCode     int
	Metadata       json.RawMessage
	// upstreamMessage holds only an explicit protocol/API message, never a local
	// transport error, body preview or metadata. It is used only for log selection.
	upstreamMessage string
	// safeMessage marks a message the gateway composed itself from the
	// client's own request (e.g. a JSON field path such as
	// generationConfig.maxOutputTokens); it skips sensitive-info masking,
	// whose domain pattern would otherwise turn field paths into "***".
	safeMessage bool
}

// Unwrap enables errors.Is / errors.As to work with NewAPIError by exposing the underlying error.
func (e *NewAPIError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func (e *NewAPIError) GetErrorCode() ErrorCode {
	if e == nil {
		return ""
	}
	return e.errorCode
}

func (e *NewAPIError) GetErrorType() ErrorType {
	if e == nil {
		return ""
	}
	return e.errorType
}

// UpstreamErrorMessage returns the explicit message retained at the error source.
// Local wrappers intentionally leave this empty; response formatting is unchanged.
func (e *NewAPIError) UpstreamErrorMessage() string {
	if e == nil {
		return ""
	}
	return e.upstreamMessage
}

func (e *NewAPIError) Error() string {
	if e == nil {
		return ""
	}
	if e.Err == nil {
		// fallback message when underlying error is missing
		return string(e.errorCode)
	}
	return kitutil.StripRequestIds(e.Err.Error())
}

func (e *NewAPIError) ErrorWithStatusCode() string {
	if e == nil {
		return ""
	}
	msg := e.Error()
	if e.StatusCode == 0 {
		return msg
	}
	if msg == "" {
		return fmt.Sprintf("status_code=%d", e.StatusCode)
	}
	return fmt.Sprintf("status_code=%d, %s", e.StatusCode, msg)
}

// MaskSensitiveError masks the upstream addresses of the channel that produced
// the error in the error text; see kitutil.MaskSensitiveInfo.
func (e *NewAPIError) MaskSensitiveError(upstreamURLs ...string) string {
	if e == nil {
		return ""
	}
	if e.Err == nil {
		return string(e.errorCode)
	}
	return kitutil.StripRequestIds(e.publicMessage(e.Err.Error(), upstreamURLs))
}

func (e *NewAPIError) publicMessage(message string, upstreamURLs []string) string {
	if e.safeMessage {
		return message
	}
	if kitutil.IsNetworkError(e.Err) || kitutil.PublicErrorText(message) != message {
		return kitutil.NetworkErrorMessage
	}
	// Providers can put the address and port in separate metadata fields.
	// WithOpenAIError also includes that metadata in the formatted message.
	if len(e.Metadata) != 0 {
		var detail any
		if kitutil.Unmarshal(e.Metadata, &detail) != nil || containsNetworkErrorDetail(detail) {
			return kitutil.NetworkErrorMessage
		}
	}
	if e.errorCode == ErrorCodeCountTokenFailed {
		return message
	}
	return kitutil.MaskSensitiveInfo(message, upstreamURLs...)
}

func containsNetworkErrorDetail(detail any) bool {
	switch value := detail.(type) {
	case string:
		return kitutil.PublicErrorText(value) != value
	case []any:
		for _, item := range value {
			if containsNetworkErrorDetail(item) {
				return true
			}
		}
	case map[string]any:
		for key, item := range value {
			switch strings.ToLower(key) {
			case "ip", "hostname", "host", "address", "port":
				return true
			}
			if containsNetworkErrorDetail(item) {
				return true
			}
		}
	}
	return false
}

func (e *NewAPIError) MaskSensitiveErrorWithStatusCode(upstreamURLs ...string) string {
	if e == nil {
		return ""
	}
	msg := e.MaskSensitiveError(upstreamURLs...)
	if e.StatusCode == 0 {
		return msg
	}
	if msg == "" {
		return fmt.Sprintf("status_code=%d", e.StatusCode)
	}
	return fmt.Sprintf("status_code=%d, %s", e.StatusCode, msg)
}

func (e *NewAPIError) SetMessage(message string) {
	e.Err = errors.New(message)
	switch rel := e.RelayError.(type) {
	case OpenAIError:
		rel.Message = message
		e.RelayError = rel
	case ClaudeError:
		rel.Message = message
		e.RelayError = rel
	default:
		e.RelayError = OpenAIError{
			Message: message,
			Type:    string(e.errorType),
			Code:    e.errorCode,
		}
	}
}

func (e *NewAPIError) relayMessage() string {
	switch rel := e.RelayError.(type) {
	case OpenAIError:
		if rel.Message != "" {
			return rel.Message
		}
	case ClaudeError:
		if rel.Message != "" {
			return rel.Message
		}
	}
	return e.Error()
}

// ToOpenAIError masks the upstream addresses in the message; pass those of the
// channel that produced the error, or none when no channel did.
func (e *NewAPIError) ToOpenAIError(upstreamURLs ...string) OpenAIError {
	var result OpenAIError
	switch e.errorType {
	case ErrorTypeOpenAIError:
		if openAIError, ok := e.RelayError.(OpenAIError); ok {
			result = openAIError
		}
	case ErrorTypeClaudeError:
		if claudeError, ok := e.RelayError.(ClaudeError); ok {
			result = OpenAIError{
				Message: e.relayMessage(),
				Type:    claudeError.Type,
				Param:   "",
				Code:    e.errorCode,
			}
		}
	default:
		result = OpenAIError{
			Message: e.relayMessage(),
			Type:    string(e.errorType),
			Param:   "",
			Code:    e.errorCode,
		}
	}
	result.Message = e.publicMessage(result.Message, upstreamURLs)
	if result.Message == kitutil.NetworkErrorMessage {
		result.Metadata = nil
		result.Param = ""
	}
	if kitutil.PublicErrorText(result.Param) != result.Param {
		result.Param = ""
	}
	if kitutil.PublicErrorText(result.Type) != result.Type {
		result.Type = string(ErrorTypeUpstreamError)
	}
	if code := fmt.Sprint(result.Code); kitutil.PublicErrorText(code) != code || containsNetworkErrorDetail(result.Code) {
		result.Code = ErrorCodeBadResponseStatusCode
	}
	if result.Message == "" {
		result.Message = string(e.errorType)
	}
	return result
}

// ToClaudeError masks the upstream addresses like ToOpenAIError.
func (e *NewAPIError) ToClaudeError(upstreamURLs ...string) ClaudeError {
	var result ClaudeError
	switch e.errorType {
	case ErrorTypeOpenAIError:
		if openAIError, ok := e.RelayError.(OpenAIError); ok {
			result = ClaudeError{
				Message: e.relayMessage(),
				Type:    claudeErrorTypeOf(openAIError, e.StatusCode),
			}
			if containsNetworkErrorDetail(openAIError.Code) {
				result.Type = string(ErrorTypeUpstreamError)
			}
		}
	case ErrorTypeClaudeError:
		if claudeError, ok := e.RelayError.(ClaudeError); ok {
			result = claudeError
		}
	default:
		// Local errors, including the fresh one relay error masking builds,
		// have no upstream type; the status decides the Anthropic type.
		result = ClaudeError{
			Message: e.relayMessage(),
			Type:    claudeErrorTypeForStatus(e.StatusCode),
		}
	}
	result.Message = e.publicMessage(result.Message, upstreamURLs)
	if kitutil.PublicErrorText(result.Type) != result.Type {
		result.Type = string(ErrorTypeUpstreamError)
	}
	if result.Message == "" {
		result.Message = string(e.errorType)
	}
	return result
}

// ToGeminiError masks upstream addresses the same way as ToClaudeError and
// returns the Google RPC status object used by Gemini streaming clients.
func (e *NewAPIError) ToGeminiError(upstreamURLs ...string) GeminiError {
	code := http.StatusInternalServerError
	if e != nil && e.StatusCode > 0 {
		code = e.StatusCode
	}
	message := ""
	errorType := ErrorTypeNewAPIError
	if e != nil {
		message = e.publicMessage(e.relayMessage(), upstreamURLs)
		errorType = e.errorType
	}
	if message == "" {
		message = string(errorType)
	}
	return GeminiError{Code: code, Message: message, Status: geminiRPCStatus(code)}
}

// geminiRPCStatus maps an HTTP status onto a Google RPC status name.
// 502 stays UNAVAILABLE so a stream failure matches the Gemini terminal frame.
func geminiRPCStatus(statusCode int) string {
	switch statusCode {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
		return "INVALID_ARGUMENT"
	case http.StatusUnauthorized:
		return "UNAUTHENTICATED"
	case http.StatusForbidden:
		return "PERMISSION_DENIED"
	case http.StatusNotFound:
		return "NOT_FOUND"
	case http.StatusConflict:
		return "ABORTED"
	case http.StatusTooManyRequests:
		return "RESOURCE_EXHAUSTED"
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return "DEADLINE_EXCEEDED"
	case http.StatusNotImplemented:
		return "UNIMPLEMENTED"
	case http.StatusBadGateway, http.StatusServiceUnavailable:
		return "UNAVAILABLE"
	}
	if statusCode >= 400 && statusCode < 500 {
		return "INVALID_ARGUMENT"
	}
	return "INTERNAL"
}

// anthropicErrorTypes are the error.type values of the Anthropic Messages API;
// Claude clients and SDKs classify errors by them.
var anthropicErrorTypes = map[string]struct{}{
	"invalid_request_error": {},
	"authentication_error":  {},
	"billing_error":         {},
	"permission_error":      {},
	"not_found_error":       {},
	"request_too_large":     {},
	"rate_limit_error":      {},
	"api_error":             {},
	"overloaded_error":      {},
	"timeout_error":         {},
}

// claudeErrorTypeOf picks the Claude error.type for an OpenAI-shaped error:
// an Anthropic type carried from upstream, else a non-empty string code (local
// error codes such as insufficient_user_quota), else the type Anthropic uses
// for the HTTP status. A nil code must never be formatted: it renders "<nil>".
func claudeErrorTypeOf(openAIError OpenAIError, statusCode int) string {
	if _, ok := anthropicErrorTypes[openAIError.Type]; ok {
		return openAIError.Type
	}
	switch code := openAIError.Code.(type) {
	case string:
		if code != "" {
			return code
		}
	case ErrorCode:
		if code != "" {
			return string(code)
		}
	}
	return claudeErrorTypeForStatus(statusCode)
}

func claudeErrorTypeForStatus(statusCode int) string {
	switch statusCode {
	case http.StatusBadRequest:
		return "invalid_request_error"
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusPaymentRequired:
		return "billing_error"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusNotFound:
		return "not_found_error"
	case http.StatusRequestEntityTooLarge:
		return "request_too_large"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	case http.StatusGatewayTimeout:
		// Our own relay deadline (relay_timeout); matches the timeout_error the
		// Claude stream terminal frame uses for the same event.
		return "timeout_error"
	case 529:
		return "overloaded_error"
	}
	if statusCode >= 400 && statusCode < 500 {
		return "invalid_request_error"
	}
	return "api_error"
}

type NewAPIErrorOptions func(*NewAPIError)

func NewError(err error, errorCode ErrorCode, ops ...NewAPIErrorOptions) *NewAPIError {
	var newErr *NewAPIError
	// 保留深层传递的 new err
	if errors.As(err, &newErr) {
		for _, op := range ops {
			op(newErr)
		}
		return newErr
	}
	e := &NewAPIError{
		Err:        err,
		RelayError: nil,
		errorType:  ErrorTypeNewAPIError,
		StatusCode: http.StatusInternalServerError,
		errorCode:  errorCode,
	}
	for _, op := range ops {
		op(e)
	}
	return e
}

func NewOpenAIError(err error, errorCode ErrorCode, statusCode int, ops ...NewAPIErrorOptions) *NewAPIError {
	var newErr *NewAPIError
	// 保留深层传递的 new err
	if errors.As(err, &newErr) {
		if newErr.RelayError == nil {
			openaiError := OpenAIError{
				Message: kitutil.StripRequestIds(newErr.Error()),
				Type:    string(errorCode),
				Code:    errorCode,
			}
			newErr.RelayError = openaiError
		}
		for _, op := range ops {
			op(newErr)
		}
		return newErr
	}
	openaiError := OpenAIError{
		Message: errorMessage(err),
		Type:    string(errorCode),
		Code:    errorCode,
	}
	e := WithOpenAIError(openaiError, statusCode)
	// This constructor also wraps local I/O and conversion errors. Only an
	// explicit source option may promote its message into the upstream log slot.
	e.upstreamMessage = ""
	for _, op := range ops {
		op(e)
	}
	return e
}

func InitOpenAIError(errorCode ErrorCode, statusCode int, ops ...NewAPIErrorOptions) *NewAPIError {
	openaiError := OpenAIError{
		Type: string(errorCode),
		Code: errorCode,
	}
	return WithOpenAIError(openaiError, statusCode, ops...)
}

func NewErrorWithStatusCode(err error, errorCode ErrorCode, statusCode int, ops ...NewAPIErrorOptions) *NewAPIError {
	e := &NewAPIError{
		Err: err,
		RelayError: OpenAIError{
			Message: errorMessage(err),
			Type:    string(errorCode),
		},
		errorType:  ErrorTypeNewAPIError,
		StatusCode: statusCode,
		errorCode:  errorCode,
	}
	for _, op := range ops {
		op(e)
	}

	return e
}

func WithOpenAIError(openAIError OpenAIError, statusCode int, ops ...NewAPIErrorOptions) *NewAPIError {
	openAIError.Message = kitutil.StripRequestIds(openAIError.Message)
	code, ok := openAIError.Code.(string)
	if !ok {
		if openAIError.Code != nil {
			code = fmt.Sprintf("%v", openAIError.Code)
		} else {
			code = "unknown_error"
		}
	}
	if openAIError.Type == "" {
		openAIError.Type = "upstream_error"
	}
	e := &NewAPIError{
		RelayError:      openAIError,
		errorType:       ErrorTypeOpenAIError,
		StatusCode:      statusCode,
		Err:             errors.New(openAIError.Message),
		errorCode:       ErrorCode(code),
		upstreamMessage: strings.TrimSpace(openAIError.Message),
	}
	// OpenRouter
	if len(openAIError.Metadata) > 0 {
		openAIError.Message = kitutil.StripRequestIds(fmt.Sprintf("%s (%s)", openAIError.Message, openAIError.Metadata))
		e.Metadata = openAIError.Metadata
		e.RelayError = openAIError
		e.Err = errors.New(openAIError.Message)
	}
	for _, op := range ops {
		op(e)
	}
	return e
}

func WithClaudeError(claudeError ClaudeError, statusCode int, ops ...NewAPIErrorOptions) *NewAPIError {
	claudeError.Message = kitutil.StripRequestIds(claudeError.Message)
	if claudeError.Type == "" {
		claudeError.Type = "upstream_error"
	}
	e := &NewAPIError{
		RelayError:      claudeError,
		errorType:       ErrorTypeClaudeError,
		StatusCode:      statusCode,
		Err:             errors.New(claudeError.Message),
		errorCode:       ErrorCode(claudeError.Type),
		upstreamMessage: strings.TrimSpace(claudeError.Message),
	}
	for _, op := range ops {
		op(e)
	}
	return e
}

func errorMessage(err error) string {
	if err == nil {
		return ""
	}
	return kitutil.StripRequestIds(err.Error())
}

func IsChannelError(err *NewAPIError) bool {
	if err == nil {
		return false
	}
	return strings.HasPrefix(string(err.errorCode), "channel:")
}

func IsSkipRetryError(err *NewAPIError) bool {
	if err == nil {
		return false
	}

	return err.skipRetry
}

func ErrOptionWithSkipRetry() NewAPIErrorOptions {
	return func(e *NewAPIError) {
		e.skipRetry = true
	}
}

// ErrOptionWithSafeMessage marks the message as composed by the gateway from
// the client's own request, so it is sent without sensitive-info masking.
// Never use it for messages that carry upstream or server-side text.
func ErrOptionWithSafeMessage() NewAPIErrorOptions {
	return func(e *NewAPIError) {
		e.safeMessage = true
	}
}

func ErrOptionWithNoRecordErrorLog() NewAPIErrorOptions {
	return func(e *NewAPIError) {
		e.recordErrorLog = kitutil.GetPointer(false)
	}
}

func ErrOptionWithStatusCode(statusCode int) NewAPIErrorOptions {
	return func(e *NewAPIError) {
		e.StatusCode = statusCode
	}
}

func ErrOptionWithHideErrMsg(replaceStr string) NewAPIErrorOptions {
	return func(e *NewAPIError) {
		if kitutil.Debug.Load() {
			fmt.Printf("ErrOptionWithHideErrMsg: %s, origin error: %s", replaceStr, e.Err)
		}
		e.Err = errors.New(replaceStr)
		e.upstreamMessage = ""
	}
}

// ErrOptionWithUpstreamMessage records a parsed upstream message without changing
// the error response, status, retry decision or private diagnostic evidence.
func ErrOptionWithUpstreamMessage(message string) NewAPIErrorOptions {
	return func(e *NewAPIError) {
		e.upstreamMessage = strings.TrimSpace(kitutil.StripRequestIds(message))
	}
}

func IsRecordErrorLog(e *NewAPIError) bool {
	if e == nil {
		return false
	}
	if e.recordErrorLog == nil {
		// default to true if not set
		return true
	}
	return *e.recordErrorLog
}
