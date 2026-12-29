package middleware

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func gatewayErrorRecorder(t *testing.T, handler gin.HandlerFunc) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/v1/chat/completions", handler)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	r.ServeHTTP(w, req)
	return w
}

func decodeGatewayError(t *testing.T, w *httptest.ResponseRecorder) (map[string]any, map[string]any) {
	t.Helper()
	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	nested, ok := body["error"].(map[string]any)
	require.True(t, ok, "body must carry the nested error object the OpenAI SDK reads: %s", w.Body.String())
	return body, nested
}

func TestAbortGatewayError_WritesSupersetEnvelope(t *testing.T) {
	w := gatewayErrorRecorder(t, func(c *gin.Context) {
		abortGatewayError(c, http.StatusForbidden, "API_KEY_EXPIRED", "API key 已过期")
	})
	require.Equal(t, http.StatusForbidden, w.Code)
	body, nested := decodeGatewayError(t, w)
	// Top level keeps the management-API shape older scripts read, plus the Anthropic SDK's type/message.
	require.Equal(t, "error", body["type"])
	require.Equal(t, "API_KEY_EXPIRED", body["code"])
	require.Equal(t, "API key 已过期", body["message"])
	// Nested object is what the OpenAI SDK parses.
	require.Equal(t, "permission_error", nested["type"])
	require.Equal(t, "API_KEY_EXPIRED", nested["code"])
	require.Equal(t, "API key 已过期", nested["message"])
	require.Contains(t, nested, "param")
	require.Equal(t, "false", w.Header().Get("x-should-retry"), "a 4xx cannot pass on a resend")
}

func TestAbortGatewayError_ServerErrorLeavesRetryToClient(t *testing.T) {
	w := gatewayErrorRecorder(t, func(c *gin.Context) {
		abortGatewayError(c, http.StatusServiceUnavailable, "API_KEY_AUTH_OVERLOADED", "API key authentication is temporarily unavailable")
	})
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	_, nested := decodeGatewayError(t, w)
	require.Equal(t, "overloaded_error", nested["type"])
	require.Empty(t, w.Header().Get("x-should-retry"))
}

func TestAbortWithQuotaError_KeepsOpenAIInsufficientQuotaShape(t *testing.T) {
	w := gatewayErrorRecorder(t, func(c *gin.Context) {
		abortWithQuotaError(c, "INSUFFICIENT_BALANCE", "Insufficient account balance")
	})
	require.Equal(t, http.StatusTooManyRequests, w.Code)
	body, nested := decodeGatewayError(t, w)
	require.Equal(t, "INSUFFICIENT_BALANCE", body["code"])
	require.Equal(t, "insufficient_quota", nested["type"])
	require.Equal(t, "insufficient_quota", nested["code"])
	require.Equal(t, "INSUFFICIENT_BALANCE", nested["reason"])
	require.Equal(t, "false", w.Header().Get("x-should-retry"))
}

func TestAbortWithSubscriptionLimit_WeeklyWindowCarriesFactsAndRetryAfter(t *testing.T) {
	weeklyLimit := 100.0
	windowStart := time.Now().Add(-6 * 24 * time.Hour)
	sub := &service.UserSubscription{WeeklyWindowStart: &windowStart, WeeklyUsageUSD: 100.12}
	group := &service.Group{WeeklyLimitUSD: &weeklyLimit}
	err := service.SubscriptionWindowLimitError(service.SubscriptionWindowWeekly, sub, group, sub.WeeklyUsageUSD)

	var marked bool
	w := gatewayErrorRecorder(t, func(c *gin.Context) {
		require.True(t, abortWithSubscriptionLimit(c, err))
		marked = service.HasOpsClientBusinessLimited(c)
	})
	require.Equal(t, http.StatusTooManyRequests, w.Code)
	require.True(t, marked, "an exhausted plan window is the user's quota, not a gateway fault")
	body, nested := decodeGatewayError(t, w)
	require.Equal(t, "USAGE_LIMIT_EXCEEDED", body["code"])
	require.Equal(t, "rate_limit_error", nested["type"])
	require.Equal(t, "USAGE_LIMIT_EXCEEDED", nested["code"])
	require.Equal(t, "WEEKLY_LIMIT_EXCEEDED", nested["reason"])
	require.Equal(t, "weekly", nested["window"])
	require.InDelta(t, 100.12, nested["used_usd"], 0.0001)
	require.InDelta(t, 100.0, nested["limit_usd"], 0.0001)
	require.NotEmpty(t, nested["resets_at"])
	require.Regexp(t, `^Weekly usage limit reached: \$100\.12 of \$100\.00 used\. Resets at \S+\.$`, nested["message"])
	require.Equal(t, body["message"], nested["message"])
	require.Equal(t, "false", w.Header().Get("x-should-retry"))
	retryAfter := w.Header().Get("Retry-After")
	require.NotEmpty(t, retryAfter)
	// The window started six days ago, so it resets in about one day.
	require.Regexp(t, `^(8[0-9]{4})$`, retryAfter)
}

func TestAbortWithSubscriptionLimit_ExpiredIsPaymentRequired(t *testing.T) {
	sub := &service.UserSubscription{ExpiresAt: time.Date(2026, 12, 9, 17, 22, 40, 0, time.FixedZone("CST", 8*3600))}
	w := gatewayErrorRecorder(t, func(c *gin.Context) {
		require.True(t, abortWithSubscriptionLimit(c, service.SubscriptionExpiredError(sub)))
	})
	require.Equal(t, http.StatusPaymentRequired, w.Code)
	_, nested := decodeGatewayError(t, w)
	require.Equal(t, "insufficient_quota", nested["type"])
	require.Equal(t, "SUBSCRIPTION_EXPIRED", nested["code"])
	require.Equal(t, "Subscription expired at 2026-12-09T17:22:40+08:00.", nested["message"])
	require.Equal(t, "2026-12-09T17:22:40+08:00", nested["expires_at"])
	require.Empty(t, w.Header().Get("Retry-After"))
}

func TestAbortWithSubscriptionLimit_IgnoresOtherErrors(t *testing.T) {
	w := gatewayErrorRecorder(t, func(c *gin.Context) {
		require.False(t, abortWithSubscriptionLimit(c, service.ErrInsufficientBalance))
		c.Status(http.StatusNoContent)
	})
	require.Equal(t, http.StatusNoContent, w.Code)
}
