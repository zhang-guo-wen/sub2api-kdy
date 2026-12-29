package middleware

import (
	"net/http"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// gatewayError is one rejection the API key middleware returns on a model
// gateway route (OpenAI, Anthropic and LiteLLM-compatible paths alike).
type gatewayError struct {
	// Status is the HTTP status code.
	Status int
	// Code is the stable machine code, also written at the top level for
	// readers of the management-API shape ({"code","message"}).
	Code string
	// Type is the OpenAI / Anthropic error.type; empty derives it from Status.
	Type string
	// ErrorCode is the nested error.code; empty reuses Code.
	ErrorCode string
	// Reason is the nested error.reason (the specific cause); empty omits it.
	Reason string
	// Message is the human-readable message.
	Message string
	// RetryAfter is written as the Retry-After header when positive (seconds).
	RetryAfter int
	// NoRetry writes x-should-retry: false, which the official OpenAI and
	// Anthropic SDKs honor, so clients do not resend a request that cannot pass.
	NoRetry bool
	// Details are extra nested error fields (window, limit_usd, resets_at, ...).
	Details map[string]any
}

// abortWithGatewayError writes e in an envelope every gateway client can read:
//
//	{"type":"error","code":CODE,"message":MSG,
//	 "error":{"type":TYPE,"code":CODE,"message":MSG,"param":null,...details}}
//
// The top-level code/message keep the shape older scripts read; the nested
// error object is what the OpenAI SDK parses (error.message), and the
// top-level type/message are what the Anthropic SDK reads. A flat
// {"code","message"} body alone makes the OpenAI SDK report
// "<status> status code (no body)".
func abortWithGatewayError(c *gin.Context, e gatewayError) {
	if c == nil {
		return
	}
	if e.Code != "" {
		c.Set("response_error_reason", e.Code)
	}
	errType := e.Type
	if errType == "" {
		errType = gatewayErrorType(e.Status)
	}
	nestedCode := e.ErrorCode
	if nestedCode == "" {
		nestedCode = e.Code
	}
	nested := gin.H{
		"type":    errType,
		"code":    nestedCode,
		"message": e.Message,
		"param":   nil,
	}
	if e.Reason != "" {
		nested["reason"] = e.Reason
	}
	for key, value := range e.Details {
		if _, taken := nested[key]; !taken {
			nested[key] = value
		}
	}
	if e.RetryAfter > 0 {
		c.Header("Retry-After", strconv.Itoa(e.RetryAfter))
	}
	if e.NoRetry {
		c.Header("x-should-retry", "false")
	}
	c.JSON(e.Status, gin.H{
		"type":    "error",
		"code":    e.Code,
		"message": e.Message,
		"error":   nested,
	})
	c.Abort()
}

// abortGatewayError writes a gateway rejection with the type derived from the
// status. Client errors (4xx) cannot pass on a resend, so they carry
// x-should-retry: false; server errors leave retrying to the client.
func abortGatewayError(c *gin.Context, status int, code, message string) {
	abortWithGatewayError(c, gatewayError{
		Status:  status,
		Code:    code,
		Message: message,
		NoRetry: status >= http.StatusBadRequest && status < http.StatusInternalServerError,
	})
}

// abortWithSubscriptionLimit writes a subscription rejection (exhausted
// usage window, or a missing / expired / suspended subscription) with the
// window facts and Retry-After clients explain and schedule it with.
// @returns false when err is not a subscription rejection; nothing is written then.
func abortWithSubscriptionLimit(c *gin.Context, err error) bool {
	resp, ok := service.DescribeSubscriptionLimit(err, time.Now())
	if !ok {
		return false
	}
	if resp.Status == http.StatusTooManyRequests {
		// Running out of a plan's window is the user's quota, not a gateway fault.
		service.MarkOpsClientBusinessLimited(c, service.OpsClientBusinessLimitedReasonSubscriptionLimit)
	}
	abortWithGatewayError(c, gatewayError{
		Status:     resp.Status,
		Code:       resp.Code,
		Type:       resp.Type,
		Reason:     resp.Reason,
		Message:    resp.Message,
		RetryAfter: resp.RetryAfter,
		NoRetry:    true,
		Details:    resp.Details,
	})
	return true
}

// gatewayErrorType maps a status to the error.type both the OpenAI and the
// Anthropic SDKs recognize.
func gatewayErrorType(status int) string {
	switch status {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
		return "invalid_request_error"
	case http.StatusUnauthorized:
		return "authentication_error"
	case http.StatusPaymentRequired:
		return "insufficient_quota"
	case http.StatusForbidden:
		return "permission_error"
	case http.StatusNotFound:
		return "not_found_error"
	case http.StatusTooManyRequests:
		return "rate_limit_error"
	case http.StatusServiceUnavailable:
		return "overloaded_error"
	}
	if status >= http.StatusBadRequest && status < http.StatusInternalServerError {
		return "invalid_request_error"
	}
	return "api_error"
}
