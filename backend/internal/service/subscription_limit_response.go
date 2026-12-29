package service

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// Subscription usage windows, as named in gateway error details.
const (
	SubscriptionWindowDaily   = "daily"
	SubscriptionWindowWeekly  = "weekly"
	SubscriptionWindowMonthly = "monthly"
)

// Metadata keys a subscription rejection carries for its client response.
const (
	subscriptionLimitMetaWindow    = "window"
	subscriptionLimitMetaLimit     = "limit_usd"
	subscriptionLimitMetaUsed      = "used_usd"
	subscriptionLimitMetaResetsAt  = "resets_at"
	subscriptionLimitMetaExpiresAt = "expires_at"
)

// Stable machine codes gateway clients route subscription rejections on.
const (
	SubscriptionLimitCodeUsageLimit = "USAGE_LIMIT_EXCEEDED"
	SubscriptionLimitCodeExpired    = "SUBSCRIPTION_EXPIRED"
	SubscriptionLimitCodeSuspended  = "SUBSCRIPTION_SUSPENDED"
	SubscriptionLimitCodeInvalid    = "SUBSCRIPTION_INVALID"
	SubscriptionLimitCodeNotFound   = "SUBSCRIPTION_NOT_FOUND"
)

// maxSubscriptionRetryAfter bounds the Retry-After a window rejection
// advertises: the longest window is monthly (30 days).
const maxSubscriptionRetryAfter = 31 * 24 * 60 * 60

// SubscriptionWindowLimitError returns the rejection for an exhausted usage
// window, carrying the facts a client explains it with: which window, its cap,
// what was used and when it resets. errors.Is still matches the window's
// sentinel (ErrDailyLimitExceeded / ErrWeeklyLimitExceeded / ErrMonthlyLimitExceeded).
// @param window - SubscriptionWindowDaily, SubscriptionWindowWeekly or SubscriptionWindowMonthly.
// @param sub - the subscription whose window ran out; nil leaves the reset time out.
// @param group - the plan the limits come from; nil leaves the cap out.
// @param used - the window's spend in USD at the time of the check.
func SubscriptionWindowLimitError(window string, sub *UserSubscription, group *Group, used float64) error {
	base, limit, resetsAt := subscriptionWindowFacts(window, sub, group)
	if base == nil {
		return ErrSubscriptionInvalid
	}
	md := map[string]string{
		subscriptionLimitMetaWindow: window,
		subscriptionLimitMetaUsed:   formatSubscriptionUSD(used),
	}
	if limit != nil {
		md[subscriptionLimitMetaLimit] = formatSubscriptionUSD(*limit)
	}
	if resetsAt != nil && !resetsAt.IsZero() {
		md[subscriptionLimitMetaResetsAt] = resetsAt.Format(time.RFC3339)
	}
	return base.WithMetadata(md)
}

// SubscriptionExpiredError returns ErrSubscriptionExpired carrying the moment
// the subscription ended, when it is known.
func SubscriptionExpiredError(sub *UserSubscription) error {
	if sub == nil || sub.ExpiresAt.IsZero() {
		return ErrSubscriptionExpired
	}
	return ErrSubscriptionExpired.WithMetadata(map[string]string{
		subscriptionLimitMetaExpiresAt: sub.ExpiresAt.Format(time.RFC3339),
	})
}

func subscriptionWindowFacts(window string, sub *UserSubscription, group *Group) (*infraerrors.ApplicationError, *float64, *time.Time) {
	switch window {
	case SubscriptionWindowDaily:
		var limit *float64
		if group != nil {
			limit = group.DailyLimitUSD
		}
		var resetsAt *time.Time
		if sub != nil {
			resetsAt = sub.DailyResetTimeForGroup(group)
		}
		return ErrDailyLimitExceeded, limit, resetsAt
	case SubscriptionWindowWeekly:
		var limit *float64
		if group != nil {
			limit = group.WeeklyLimitUSD
		}
		var resetsAt *time.Time
		if sub != nil {
			resetsAt = sub.WeeklyResetTime()
		}
		return ErrWeeklyLimitExceeded, limit, resetsAt
	case SubscriptionWindowMonthly:
		var limit *float64
		if group != nil {
			limit = group.MonthlyLimitUSD
		}
		var resetsAt *time.Time
		if sub != nil {
			resetsAt = sub.MonthlyResetTime()
		}
		return ErrMonthlyLimitExceeded, limit, resetsAt
	default:
		return nil, nil, nil
	}
}

// formatSubscriptionUSD renders a dollar amount for client messages: two
// decimals for ordinary amounts, full precision for sub-cent caps.
func formatSubscriptionUSD(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "0.00"
	}
	if v != 0 && math.Abs(v) < 0.01 {
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return strconv.FormatFloat(v, 'f', 2, 64)
}

// SubscriptionLimitResponse is how a gateway answers a subscription rejection.
//
// Message is a fixed English sentence; clients translate by Code/Reason and the
// Details fields, so the sentence templates are part of the contract.
type SubscriptionLimitResponse struct {
	// Status is the HTTP status: 429 for an exhausted window (it recovers on
	// its own), 402 for a subscription that is missing, expired or suspended.
	Status int
	// Code is the stable machine code (USAGE_LIMIT_EXCEEDED, SUBSCRIPTION_*).
	Code string
	// Type is the OpenAI/Anthropic error.type.
	Type string
	// Reason is the specific rejection (DAILY_LIMIT_EXCEEDED, WEEKLY_..., SUBSCRIPTION_EXPIRED, ...).
	Reason string
	// Message is the English client message.
	Message string
	// RetryAfter is the number of seconds until the window resets; 0 when unknown or not applicable.
	RetryAfter int
	// Details are the extra error fields: window, limit_usd, used_usd, resets_at, expires_at.
	Details map[string]any
}

// DescribeSubscriptionLimit reports whether err is a subscription window or
// validity rejection and, if so, the response gateways send for it.
// @param err - the rejection from subscription or billing checks.
// @param now - the clock the Retry-After is measured against.
func DescribeSubscriptionLimit(err error, now time.Time) (SubscriptionLimitResponse, bool) {
	if err == nil {
		return SubscriptionLimitResponse{}, false
	}
	var window string
	switch {
	case errors.Is(err, ErrDailyLimitExceeded):
		window = SubscriptionWindowDaily
	case errors.Is(err, ErrWeeklyLimitExceeded):
		window = SubscriptionWindowWeekly
	case errors.Is(err, ErrMonthlyLimitExceeded):
		window = SubscriptionWindowMonthly
	}
	md := map[string]string{}
	if appErr := infraerrors.FromError(err); appErr != nil && appErr.Metadata != nil {
		md = appErr.Metadata
	}
	if window != "" {
		return describeSubscriptionWindowLimit(window, md, now), true
	}

	resp := SubscriptionLimitResponse{
		Status:  http.StatusPaymentRequired,
		Type:    "insufficient_quota",
		Details: map[string]any{},
	}
	switch {
	case errors.Is(err, ErrSubscriptionExpired):
		resp.Code = SubscriptionLimitCodeExpired
		resp.Message = "Subscription has expired."
		if expiresAt := strings.TrimSpace(md[subscriptionLimitMetaExpiresAt]); expiresAt != "" {
			resp.Message = "Subscription expired at " + expiresAt + "."
			resp.Details[subscriptionLimitMetaExpiresAt] = expiresAt
		}
	case errors.Is(err, ErrSubscriptionSuspended):
		resp.Code = SubscriptionLimitCodeSuspended
		resp.Message = "Subscription is suspended."
	case errors.Is(err, ErrSubscriptionInvalid):
		resp.Code = SubscriptionLimitCodeInvalid
		resp.Message = "Subscription is invalid or expired."
	case errors.Is(err, ErrSubscriptionNotFound):
		resp.Code = SubscriptionLimitCodeNotFound
		resp.Message = "No active subscription for this plan."
	default:
		return SubscriptionLimitResponse{}, false
	}
	resp.Reason = resp.Code
	return resp, true
}

func describeSubscriptionWindowLimit(window string, md map[string]string, now time.Time) SubscriptionLimitResponse {
	resp := SubscriptionLimitResponse{
		Status:  http.StatusTooManyRequests,
		Code:    SubscriptionLimitCodeUsageLimit,
		Type:    "rate_limit_error",
		Reason:  strings.ToUpper(window) + "_LIMIT_EXCEEDED",
		Details: map[string]any{subscriptionLimitMetaWindow: window},
	}
	title := strings.ToUpper(window[:1]) + window[1:]
	var b strings.Builder
	b.WriteString(title)
	b.WriteString(" usage limit reached")
	used, hasUsed := md[subscriptionLimitMetaUsed]
	limit, hasLimit := md[subscriptionLimitMetaLimit]
	if hasUsed && hasLimit {
		b.WriteString(": $")
		b.WriteString(used)
		b.WriteString(" of $")
		b.WriteString(limit)
		b.WriteString(" used")
	}
	b.WriteString(".")
	if hasUsed {
		if v, err := strconv.ParseFloat(used, 64); err == nil {
			resp.Details[subscriptionLimitMetaUsed] = v
		}
	}
	if hasLimit {
		if v, err := strconv.ParseFloat(limit, 64); err == nil {
			resp.Details[subscriptionLimitMetaLimit] = v
		}
	}
	if resetsAt := strings.TrimSpace(md[subscriptionLimitMetaResetsAt]); resetsAt != "" {
		if t, err := time.Parse(time.RFC3339, resetsAt); err == nil {
			b.WriteString(" Resets at ")
			b.WriteString(resetsAt)
			b.WriteString(".")
			resp.Details[subscriptionLimitMetaResetsAt] = resetsAt
			resp.RetryAfter = subscriptionRetryAfterSeconds(t, now)
		}
	}
	resp.Message = b.String()
	return resp
}

func subscriptionRetryAfterSeconds(resetsAt, now time.Time) int {
	remaining := resetsAt.Sub(now)
	if remaining <= 0 {
		return 1
	}
	seconds := int(math.Ceil(remaining.Seconds()))
	if seconds > maxSubscriptionRetryAfter {
		return maxSubscriptionRetryAfter
	}
	return seconds
}
