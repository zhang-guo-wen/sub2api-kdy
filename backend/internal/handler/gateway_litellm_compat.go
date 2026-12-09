package handler

// LiteLLM 兼容的自助查询接口。
//
// 老版本的账号管理插件（dsh-account 0.2.x 及之前的「额度」卡片）按 LiteLLM 的
// 口径读取四个路径：GET /user/info、GET /key/info、GET /user/daily/activity、
// GET /team/daily/activity。它们和 sub2api 自己的 /v1/account/* 是同一批数据，
// 只是形状不同，所以这里用订阅配额翻译过去：
//
//   - 周额度、团队额度、组织额度统一返回「订阅套餐额度」（同一个数）；
//   - 没有订阅时额度为 0，但接口照常 200，不返回错误；
//   - 用量按这把 key 的每日扣费翻译成 LiteLLM 的 results[].metrics。

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/timezone"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

// litellmBudget 是翻译后的套餐额度：最紧的一档限额与它已用的部分。
type litellmBudget struct {
	// Limit 为 0 表示没有订阅（页面上按 0 显示）。
	Limit     float64
	Used      float64
	Duration  string
	ResetAt   *time.Time
	TeamID    int64
	TeamName  string
	Unlimited bool
}

// litellmBudgetFor 取这个用户当前订阅里最紧的一档额度，口径与 /v1/account 的
// 「订阅剩余额度」一致：先按懒重置算出生效用量，再取剩余最小的那个窗口。
func (h *GatewayHandler) litellmBudgetFor(ctx context.Context, userID int64) litellmBudget {
	out := litellmBudget{Duration: "30d"}
	if h == nil || h.apiKeyService == nil {
		return out
	}
	subs, err := h.apiKeyService.ListActiveSubscriptions(ctx, userID)
	if err != nil || len(subs) == 0 {
		return out
	}
	now := timezone.Now()
	best := -1
	bestRemaining := 0.0
	for i := range subs {
		sub := subs[i]
		if sub.Group == nil || !sub.IsActive() {
			continue
		}
		remaining := h.calculateSubscriptionRemainingAt(sub.Group, &sub, now)
		if remaining < 0 { // 套餐没有限额
			if best < 0 {
				best, bestRemaining = i, -1
			}
			continue
		}
		if best < 0 || (bestRemaining >= 0 && remaining < bestRemaining) {
			best, bestRemaining = i, remaining
		}
	}
	if best < 0 {
		return out
	}
	sub := subs[best]
	group := sub.Group
	effective := lazyResetSubscriptionUsageAt(group, &sub, now)
	out.TeamID = group.ID
	out.TeamName = group.Name
	// 旧卡片把三层额度并排显示，这里统一报「套餐额度」：优先月额度，其次周、
	// 最后按日；三个窗口都没有限额时按不限量处理。
	switch {
	case group.HasMonthlyLimit():
		out.Limit, out.Used, out.Duration = *group.MonthlyLimitUSD, effective.MonthlyUsageUSD, "30d"
		out.ResetAt = litellmResetAt(effective.MonthlyWindowStart, 30*24*time.Hour)
	case group.HasWeeklyLimit():
		out.Limit, out.Used, out.Duration = *group.WeeklyLimitUSD, effective.WeeklyUsageUSD, "7d"
		out.ResetAt = litellmResetAt(effective.WeeklyWindowStart, 7*24*time.Hour)
	case group.HasDailyLimit():
		out.Limit, out.Used, out.Duration = *group.DailyLimitUSD, effective.DailyUsageUSD, "1d"
		out.ResetAt = litellmResetAt(effective.DailyWindowStart, 24*time.Hour)
	default:
		out.Unlimited = true
	}
	return out
}

// litellmResetAt 由窗口起点推出下次重置时间；没有起点时不给时间。
func litellmResetAt(start *time.Time, window time.Duration) *time.Time {
	if start == nil {
		return nil
	}
	reset := start.Add(window).UTC()
	return &reset
}

// litellmTime 按 LiteLLM 的写法输出时间，零值输出空串。
func litellmTime(value *time.Time) string {
	if value == nil {
		return ""
	}
	return value.UTC().Format(time.RFC3339)
}

// litellmAlias 是旧卡片显示的「昵称」：优先用用户名，其次邮箱前缀。
func (h *GatewayHandler) litellmAlias(ctx context.Context, userID int64) string {
	if h == nil || h.userService == nil {
		return fmt.Sprintf("user-%d", userID)
	}
	user, err := h.userService.GetByID(ctx, userID)
	if err != nil || user == nil {
		return fmt.Sprintf("user-%d", userID)
	}
	if name := strings.TrimSpace(user.Username); name != "" {
		return name
	}
	if email := strings.TrimSpace(user.Email); email != "" {
		return strings.SplitN(email, "@", 2)[0]
	}
	return fmt.Sprintf("user-%d", userID)
}

// litellmTeam 是 /user/info 里 teams[0] 的形状。
func (h *GatewayHandler) litellmTeam(budget litellmBudget) gin.H {
	return gin.H{
		"team_id":         fmt.Sprintf("%d", budget.TeamID),
		"team_alias":      budget.TeamName,
		"max_budget":      budget.Limit,
		"spend":           budget.Used,
		"budget_duration": budget.Duration,
		"budget_reset_at": litellmTime(budget.ResetAt),
		"soft_budget":     0,
		"tpm_limit":       0,
		"rpm_limit":       0,
		"budget_id":       "",
	}
}

// LiteLLMUserInfo 回答 GET /user/info：用户层与团队层都用订阅套餐额度。
func (h *GatewayHandler) LiteLLMUserInfo(c *gin.Context) {
	apiKey, ok := h.keyInfoSubject(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	budget := h.litellmBudgetFor(ctx, apiKey.UserID)
	teams := make([]gin.H, 0, 1)
	if budget.TeamName != "" {
		teams = append(teams, h.litellmTeam(budget))
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{
		"user_id": fmt.Sprintf("%d", apiKey.UserID),
		"user_info": gin.H{
			"user_id":         fmt.Sprintf("%d", apiKey.UserID),
			"user_alias":      h.litellmAlias(ctx, apiKey.UserID),
			"max_budget":      budget.Limit,
			"spend":           budget.Used,
			"budget_duration": budget.Duration,
			"budget_reset_at": litellmTime(budget.ResetAt),
			"teams":           litellmTeamIDs(teams),
			"models":          []string{},
			"tpm_limit":       0,
			"rpm_limit":       0,
		},
		"teams":     teams,
		"keys":      []any{},
		"user_role": "internal_user",
	})
}

// litellmTeamIDs 取 teams 里的 team_id，供 user_info.teams 使用。
func litellmTeamIDs(teams []gin.H) []string {
	out := make([]string, 0, len(teams))
	for _, team := range teams {
		if id, ok := team["team_id"].(string); ok && id != "" {
			out = append(out, id)
		}
	}
	return out
}

// LiteLLMKeyInfo 回答 GET /key/info：密钥自己的配额优先，没有就回落到套餐额度。
func (h *GatewayHandler) LiteLLMKeyInfo(c *gin.Context) {
	apiKey, ok := h.keyInfoSubject(c)
	if !ok {
		return
	}
	budget := h.litellmBudgetFor(c.Request.Context(), apiKey.UserID)
	limit, spend := budget.Limit, budget.Used
	if apiKey.Quota > 0 {
		limit, spend = apiKey.Quota, apiKey.QuotaUsed
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{
		"info": gin.H{
			"key_alias":       apiKey.Name,
			"key_name":        apiKey.Name,
			"spend":           spend,
			"max_budget":      limit,
			"budget_duration": budget.Duration,
			"budget_reset_at": litellmTime(budget.ResetAt),
			"team_id":         fmt.Sprintf("%d", budget.TeamID),
			"user_id":         fmt.Sprintf("%d", apiKey.UserID),
			"models":          []string{},
		},
	})
}

// litellmDailyResults 把一把 key 的每日扣费翻译成 LiteLLM 的 results 形状。
func (h *GatewayHandler) litellmDailyResults(ctx context.Context, apiKey *service.APIKey, c *gin.Context) []gin.H {
	from, to := litellmRange(c)
	if h == nil || h.usageService == nil {
		return []gin.H{}
	}
	points, err := h.usageService.GetAPIKeyDailyUsage(ctx, apiKey.UserID, apiKey.ID, from, to)
	if err != nil {
		return []gin.H{}
	}
	results := make([]gin.H, 0, len(points))
	for _, point := range points {
		results = append(results, gin.H{
			"date": point.Date,
			"metrics": gin.H{
				"spend":                       point.ActualCost,
				"cost":                        point.Cost,
				"api_requests":                point.Requests,
				"total_tokens":                point.TotalTokens,
				"prompt_tokens":               point.InputTokens,
				"completion_tokens":           point.OutputTokens,
				"cache_read_input_tokens":     point.CacheReadTokens,
				"cache_creation_input_tokens": point.CacheWriteTokens,
			},
			"breakdown": gin.H{"models": gin.H{}},
		})
	}
	return results
}

// litellmRange 读老插件带的日期参数，缺省给最近七天。
func litellmRange(c *gin.Context) (time.Time, time.Time) {
	loc := timezone.Location()
	now := timezone.NowInUserLocation("")
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	from, to := today.AddDate(0, 0, -6), today.AddDate(0, 0, 1)
	if raw := strings.TrimSpace(c.Query("start_date")); raw != "" {
		if parsed, err := time.ParseInLocation("2006-01-02", raw, loc); err == nil {
			from = parsed
		}
	}
	if raw := strings.TrimSpace(c.Query("end_date")); raw != "" {
		if parsed, err := time.ParseInLocation("2006-01-02", raw, loc); err == nil {
			to = parsed.AddDate(0, 0, 1)
		}
	}
	if !to.After(from) {
		from, to = today.AddDate(0, 0, -6), today.AddDate(0, 0, 1)
	}
	return from, to
}

// LiteLLMDailyActivity 回答 GET /user/daily/activity。
func (h *GatewayHandler) LiteLLMDailyActivity(c *gin.Context) {
	apiKey, ok := h.keyInfoSubject(c)
	if !ok {
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"results": h.litellmDailyResults(c.Request.Context(), apiKey, c)})
}

// LiteLLMTeamDailyActivity 回答 GET /team/daily/activity：团队就是订阅套餐，
// 用量与用户层一样取这把 key 的每日扣费。
func (h *GatewayHandler) LiteLLMTeamDailyActivity(c *gin.Context) {
	apiKey, ok := h.keyInfoSubject(c)
	if !ok {
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{"results": h.litellmDailyResults(c.Request.Context(), apiKey, c)})
}
