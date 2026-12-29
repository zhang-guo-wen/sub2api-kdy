package service

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestSubscriptionWindowLimitError_KeepsSentinelIdentity(t *testing.T) {
	limit := 5.0
	start := time.Now().Add(-time.Hour)
	sub := &UserSubscription{DailyWindowStart: &start, WeeklyWindowStart: &start, MonthlyWindowStart: &start}
	group := &Group{DailyLimitUSD: &limit, WeeklyLimitUSD: &limit, MonthlyLimitUSD: &limit}

	require.ErrorIs(t, SubscriptionWindowLimitError(SubscriptionWindowDaily, sub, group, 5), ErrDailyLimitExceeded)
	require.ErrorIs(t, SubscriptionWindowLimitError(SubscriptionWindowWeekly, sub, group, 5), ErrWeeklyLimitExceeded)
	require.ErrorIs(t, SubscriptionWindowLimitError(SubscriptionWindowMonthly, sub, group, 5), ErrMonthlyLimitExceeded)
	require.ErrorIs(t, SubscriptionWindowLimitError("yearly", sub, group, 5), ErrSubscriptionInvalid)
}

func TestDescribeSubscriptionLimit_MonthlyWindow(t *testing.T) {
	limit := 200.0
	start := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	sub := &UserSubscription{MonthlyWindowStart: &start}
	group := &Group{MonthlyLimitUSD: &limit}
	err := SubscriptionWindowLimitError(SubscriptionWindowMonthly, sub, group, 200.5)

	now := start.Add(29 * 24 * time.Hour)
	resp, ok := DescribeSubscriptionLimit(err, now)
	require.True(t, ok)
	require.Equal(t, http.StatusTooManyRequests, resp.Status)
	require.Equal(t, "USAGE_LIMIT_EXCEEDED", resp.Code)
	require.Equal(t, "MONTHLY_LIMIT_EXCEEDED", resp.Reason)
	require.Equal(t, "rate_limit_error", resp.Type)
	require.Equal(t, "Monthly usage limit reached: $200.50 of $200.00 used. Resets at "+sub.MonthlyResetTime().Format(time.RFC3339)+".", resp.Message)
	require.Equal(t, 24*60*60, resp.RetryAfter)
	require.Equal(t, "monthly", resp.Details["window"])
}

func TestDescribeSubscriptionLimit_BareSentinelStillDescribed(t *testing.T) {
	// Callers that still return the bare sentinel (no metadata) get a message without amounts.
	resp, ok := DescribeSubscriptionLimit(ErrWeeklyLimitExceeded, time.Now())
	require.True(t, ok)
	require.Equal(t, http.StatusTooManyRequests, resp.Status)
	require.Equal(t, "Weekly usage limit reached.", resp.Message)
	require.Zero(t, resp.RetryAfter)
}

func TestDescribeSubscriptionLimit_ValidityRejectionsArePaymentRequired(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{ErrSubscriptionExpired, "SUBSCRIPTION_EXPIRED"},
		{ErrSubscriptionSuspended, "SUBSCRIPTION_SUSPENDED"},
		{ErrSubscriptionInvalid, "SUBSCRIPTION_INVALID"},
		{ErrSubscriptionNotFound, "SUBSCRIPTION_NOT_FOUND"},
	} {
		resp, ok := DescribeSubscriptionLimit(tc.err, time.Now())
		require.True(t, ok, tc.code)
		require.Equal(t, http.StatusPaymentRequired, resp.Status, tc.code)
		require.Equal(t, tc.code, resp.Code)
		require.Equal(t, "insufficient_quota", resp.Type)
		require.NotEmpty(t, resp.Message)
	}
}

func TestDescribeSubscriptionLimit_UnrelatedErrors(t *testing.T) {
	_, ok := DescribeSubscriptionLimit(errors.New("boom"), time.Now())
	require.False(t, ok)
	_, ok = DescribeSubscriptionLimit(nil, time.Now())
	require.False(t, ok)
}

func TestSubscriptionRetryAfterSeconds_Bounds(t *testing.T) {
	now := time.Now()
	require.Equal(t, 1, subscriptionRetryAfterSeconds(now.Add(-time.Minute), now))
	require.Equal(t, maxSubscriptionRetryAfter, subscriptionRetryAfterSeconds(now.Add(400*24*time.Hour), now))
}

func TestFormatSubscriptionUSD(t *testing.T) {
	require.Equal(t, "100.00", formatSubscriptionUSD(100))
	require.Equal(t, "100.12", formatSubscriptionUSD(100.1234))
	require.Equal(t, "0.005", formatSubscriptionUSD(0.005))
	require.Equal(t, "0.00", formatSubscriptionUSD(0))
}
