package service

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/model"
	kitdto "github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/system_setting"

	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestShouldRetryRelayErrorHonorsChannelPinOnChannelError(t *testing.T) {
	err := types.NewError(errors.New("channel failed"), types.ErrorCodeChannelNoAvailableKey)
	for _, test := range []struct {
		name      string
		pin       *dto.ChannelPin
		wantRetry bool
	}{
		{name: "unrestricted channel error", wantRetry: true},
		{
			name: "single attempt pin suppresses channel error retry",
			pin: &dto.ChannelPin{
				ChannelId: 1, Source: dto.PinSourceToken, Rank: dto.PinRankToken, RetryMode: dto.PinRetrySingleAttempt,
			},
			wantRetry: false,
		},
		{
			name: "origin task pin permits retry on the same channel",
			pin: &dto.ChannelPin{
				ChannelId: 1, Source: dto.PinSourceOriginTask, Rank: dto.PinRankOriginTask, RetryMode: dto.PinRetrySameChannel,
			},
			wantRetry: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			if test.pin != nil {
				GetChannelConstraints(c).AddPin(*test.pin)
			}
			assert.Equal(t, test.wantRetry, ShouldRetryRelayError(c, err, 1))
		})
	}
}

func TestProcessChannelErrorMasksDisableReasonAndNotification(t *testing.T) {
	previousDB, previousType := model.DB, common.MainDatabaseType()
	previousCache, previousRedis := common.MemoryCacheEnabled, common.RedisEnabled
	previousAutoDisable, previousErrorLog := common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled
	previousNotifyLimit := constant.NotifyLimitCount
	previousClient, previousWorker := httpClient, system_setting.WorkerUrl
	fetch := system_setting.GetFetchSetting()
	previousFetch := *fetch
	t.Cleanup(func() {
		model.DB = previousDB
		common.SetMainDatabaseType(previousType)
		common.MemoryCacheEnabled, common.RedisEnabled = previousCache, previousRedis
		common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled = previousAutoDisable, previousErrorLog
		constant.NotifyLimitCount = previousNotifyLimit
		httpClient, system_setting.WorkerUrl = previousClient, previousWorker
		*fetch = previousFetch
	})
	database, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := database.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, database.AutoMigrate(&model.Channel{}, &model.Ability{}, &model.User{}))
	model.DB = database
	common.SetMainDatabaseType(common.DatabaseTypeSQLite)
	common.MemoryCacheEnabled, common.RedisEnabled = false, false
	common.AutomaticDisableChannelEnabled, constant.ErrorLogEnabled = true, false
	constant.NotifyLimitCount = 10
	channel := &model.Channel{Name: "relay-review", Key: "fixture-key", Type: 1, Status: common.ChannelStatusEnabled, Group: "default", Models: "test-model"}
	require.NoError(t, channel.Insert())
	notifications := make(chan []byte, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		notifications <- body
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	httpClient, system_setting.WorkerUrl = server.Client(), ""
	fetch.EnableSSRFProtection = false
	settings, err := common.Marshal(kitdto.UserSetting{NotifyType: kitdto.NotifyTypeWebhook, WebhookUrl: server.URL})
	require.NoError(t, err)
	root := &model.User{Username: "notification-test-root", Role: common.RoleRootUser, Status: common.UserStatusEnabled, Setting: string(settings)}
	require.NoError(t, database.Create(root).Error)
	notifyKey := fmt.Sprintf("%d:%s:%s", root.Id, formatNotifyType(channel.Id, common.ChannelStatusAutoDisabled), time.Now().Format("2006010215"))
	notifyLimitStore.Delete(notifyKey)
	t.Cleanup(func() { notifyLimitStore.Delete(notifyKey) })
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, "https://private.example.com")
	apiErr := types.NewErrorWithStatusCode(errors.New("upstream https://private.example.com/path?token=review-token api_key:review-secret"), types.ErrorCodeChannelNoAvailableKey, http.StatusUnauthorized)
	ProcessChannelError(c, types.ChannelError{ChannelId: channel.Id, ChannelName: channel.Name, AutoBan: true}, apiErr, nil)
	var notification WebhookPayload
	select {
	case payload := <-notifications:
		require.NoError(t, common.Unmarshal(payload, &notification))
	case <-time.After(5 * time.Second):
		t.Fatal("automatic channel-disable notification was not delivered")
	}
	loaded, err := model.GetChannelById(channel.Id, true)
	require.NoError(t, err)
	assert.Equal(t, common.ChannelStatusAutoDisabled, loaded.Status)
	wantReason := "status_code=401, upstream https://***.com/***?token=*** api_key:***"
	assert.Equal(t, wantReason, loaded.GetOtherInfo()["status_reason"])
	assert.Contains(t, notification.Content, wantReason)
	assert.NotContains(t, notification.Content, "review-token")
	assert.NotContains(t, notification.Content, "review-secret")
	assert.Equal(t, http.StatusUnauthorized, apiErr.StatusCode)
}

// Only addresses the admin configured are masked: a channel on the base URL
// new-api presets reaches a public official endpoint, and so do adaptors that
// build official endpoints themselves.
func TestUpstreamAddressesMaskOnlyConfiguredAddresses(t *testing.T) {
	for _, tc := range []struct {
		name        string
		channelType int
		baseURL     string
		origin      string
		proxyEnv    string
		message     string
		want        string
	}{
		{
			name:        "preset base URL stays readable",
			channelType: constant.ChannelTypeAnthropic,
			baseURL:     "https://api.anthropic.com",
			origin:      "https://api.anthropic.com",
			message:     "request to https://api.anthropic.com/v1/messages failed, see https://platform.claude.com/docs/en/build-with-claude/task-budgets",
			want:        "request to https://api.anthropic.com/v1/messages failed, see https://platform.claude.com/docs/en/build-with-claude/task-budgets",
		},
		{
			name:        "official endpoint built by the adaptor stays readable",
			channelType: constant.ChannelTypeVertexAi,
			origin:      "https://us-central1-aiplatform.googleapis.com",
			message:     "request to https://us-central1-aiplatform.googleapis.com/v1/projects failed",
			want:        "request to https://us-central1-aiplatform.googleapis.com/v1/projects failed",
		},
		{
			name:        "configured base URL is masked",
			channelType: constant.ChannelTypeOpenAI,
			baseURL:     "https://relay.private.example",
			origin:      "https://relay.private.example",
			message:     "request to https://relay.private.example/v1/chat/completions failed",
			want:        "request to https://***.example/***/***/*** failed",
		},
		{
			name:        "absolute Advanced Custom route is masked",
			channelType: constant.ChannelTypeAdvancedCustom,
			origin:      "https://route.private.example",
			message:     "dial tcp: lookup route.private.example: no such host",
			want:        "dial tcp: lookup ***.***.example: no such host",
		},
		{
			name:        "environment proxy is masked on a preset channel",
			channelType: constant.ChannelTypeAnthropic,
			baseURL:     "https://api.anthropic.com",
			proxyEnv:    "http://egress.private.invalid:8080",
			message:     "proxyconnect tcp: dial tcp: lookup egress.private.invalid: no such host",
			want:        "proxyconnect tcp: dial tcp: lookup ***.***.invalid: no such host",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HTTPS_PROXY", tc.proxyEnv)
			t.Setenv("HTTP_PROXY", "")
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			common.SetContextKey(c, constant.ContextKeyChannelType, tc.channelType)
			common.SetContextKey(c, constant.ContextKeyChannelBaseUrl, tc.baseURL)
			common.SetContextKey(c, constant.ContextKeyUpstreamRequestOrigin, tc.origin)
			apiErr := types.NewErrorWithStatusCode(errors.New(tc.message), types.ErrorCodeBadResponseStatusCode, http.StatusBadGateway)

			assert.Equal(t, tc.want, apiErr.ToOpenAIError(common.UpstreamAddresses(c)...).Message)
		})
	}
}

func TestDecideRelayRetryReasons(t *testing.T) {
	upstream := func(status int) *types.NewAPIError {
		return types.NewOpenAIError(errors.New("upstream"), types.ErrorCodeBadResponseStatusCode, status)
	}
	for _, tc := range []struct {
		name    string
		err     *types.NewAPIError
		retries int
		setup   func(*gin.Context)
		want    PolicyDecision
	}{
		{name: "retry status matched", err: upstream(http.StatusTooManyRequests), retries: 1, want: PolicyDecision{Action: "retry", Reason: "retry_status_matched", Source: "global"}},
		{name: "status outside retry rules", err: upstream(http.StatusBadRequest), retries: 1, want: PolicyDecision{Action: "stop", Reason: "status_not_retryable", Source: "global"}},
		{name: "attempt budget exhausted", err: upstream(http.StatusTooManyRequests), retries: 0, want: PolicyDecision{Action: "stop", Reason: "attempt_budget_exhausted", Source: "global"}},
		{name: "always skipped status", err: upstream(http.StatusGatewayTimeout), retries: 1, want: PolicyDecision{Action: "stop", Reason: "system_retry_exclusion", Source: "system"}},
		{name: "success status never retries", err: upstream(http.StatusOK), retries: 1, want: PolicyDecision{Action: "stop", Reason: "system_retry_exclusion", Source: "system"}},
		{name: "skip retry error", err: types.NewErrorWithStatusCode(errors.New("local"), types.ErrorCodeInvalidRequest, http.StatusBadRequest, types.ErrOptionWithSkipRetry()), retries: 1, want: PolicyDecision{Action: "stop", Reason: "non_retryable_error", Source: "system"}},
		{name: "channel error retries without budget", err: types.NewError(errors.New("no key"), types.ErrorCodeChannelNoAvailableKey), retries: 0, want: PolicyDecision{Action: "retry", Reason: "channel_error", Source: "system"}},
		{name: "channel request timeout retries whatever its status", err: types.NewErrorWithStatusCode(errors.New("bad response"), types.ErrorCodeUpstreamTimeout, http.StatusGatewayTimeout), retries: 1, want: PolicyDecision{Action: "retry", Reason: "channel_request_timeout", Source: "channel"}},
		{name: "channel request timeout needs the budget", err: types.NewErrorWithStatusCode(errors.New("bad response"), types.ErrorCodeUpstreamTimeout, http.StatusBadGateway), retries: 0, want: PolicyDecision{Action: "stop", Reason: "attempt_budget_exhausted", Source: "global"}},
		{name: "channel request timeout after the response started", err: types.NewErrorWithStatusCode(errors.New("bad response"), types.ErrorCodeUpstreamTimeout, http.StatusBadGateway, types.ErrOptionWithSkipRetry()), retries: 1, want: PolicyDecision{Action: "stop", Reason: "non_retryable_error", Source: "system"}},
		{name: "single attempt pin", err: upstream(http.StatusTooManyRequests), retries: 1, setup: func(c *gin.Context) {
			GetChannelConstraints(c).AddPin(dto.ChannelPin{ChannelId: 1, Source: dto.PinSourceToken, Rank: dto.PinRankToken, RetryMode: dto.PinRetrySingleAttempt})
		}, want: PolicyDecision{Action: "stop", Reason: "pinned_channel", Source: "channel_constraint"}},
		{name: "strict session", err: upstream(http.StatusTooManyRequests), retries: 1, setup: func(c *gin.Context) {
			c.Set(ginKeyChannelAffinitySkipRetry, true)
			RequestPolicy(c).SessionModeSource = "global"
		}, want: PolicyDecision{Action: "stop", Reason: "strict_session", Source: "global"}},
		{name: "nil error", retries: 1, want: PolicyDecision{Action: "stop", Reason: "request_completed", Source: "system"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			if tc.setup != nil {
				tc.setup(c)
			}
			decision := DecideRelayRetry(c, tc.err, tc.retries)
			assert.Equal(t, tc.want, decision)
			assert.Equal(t, tc.want.Action == "retry", ShouldRetryRelayError(c, tc.err, tc.retries))
		})
	}
}

func TestRequestPolicyEventsReachLogAdminInfo(t *testing.T) {
	previousAutoDisable := common.AutomaticDisableChannelEnabled
	common.AutomaticDisableChannelEnabled = true
	t.Cleanup(func() { common.AutomaticDisableChannelEnabled = previousAutoDisable })
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	c.Set("auto_ban", true)
	c.Set("channel_id", 7)
	state := RequestPolicy(c)
	state.BeginAttempt(&model.Channel{Id: 7}, "default")
	apiErr := types.NewOpenAIError(errors.New("invalid credential"), types.ErrorCodeBadResponseStatusCode, http.StatusUnauthorized)
	RecordPolicyFailure(c, 7, apiErr, DecideRelayRetry(c, apiErr, 0))

	failed := model.NewLogOther()
	AppendRelayLogAdminInfo(c, nil, failed)
	events, ok := failed.Snapshot()["admin_info"].(map[string]any)["request_policy"].([]PolicyEvent)
	require.True(t, ok, "a failed relay exposes its decision events to administrators")
	require.Len(t, events, 3)
	assert.Equal(t, PolicyDecision{Action: "attempt", Reason: "channel_selected", Source: "routing"}, events[0].Decision)
	assert.Equal(t, "default", events[0].Group)
	assert.Equal(t, PolicyDecision{Action: "failure", Reason: "upstream_failure", Source: "upstream"}, events[1].Decision)
	assert.Equal(t, http.StatusUnauthorized, events[1].Status)
	assert.Equal(t, PolicyDecision{Action: "stop", Reason: "attempt_budget_exhausted", Source: "global"}, events[2].Decision)
	assert.Equal(t, "channel_disable_requested", events[2].Health, "the health entry follows the automatic disable rules")
	common.SetContextKey(c, constant.ContextKeyChannelIsMultiKey, true)
	RecordPolicyFailure(c, 7, apiErr, DecideRelayRetry(c, apiErr, 0))
	assert.Equal(t, "key_disable_requested", state.Events()[4].Health)

	state.BeginAttempt(&model.Channel{Id: 8}, "default")
	c.Set("channel_id", 8)
	MarkRequestPolicySuccess(c, nil)
	MarkRequestPolicySuccess(c, nil)
	succeeded := model.NewLogOther()
	AppendRelayLogAdminInfo(c, nil, succeeded)
	events, ok = succeeded.Snapshot()["admin_info"].(map[string]any)["request_policy"].([]PolicyEvent)
	require.True(t, ok, "a successful relay exposes its decision events to administrators")
	require.Len(t, events, 7, "the outcome is recorded once")
	assert.Equal(t, PolicyDecision{Action: "success", Reason: "request_completed", Source: "upstream"}, events[6].Decision)
	assert.Equal(t, 8, events[6].ChannelID)
	assert.Equal(t, 2, events[6].Attempt)
	assert.True(t, state.Successful)

	untouched, _ := gin.CreateTestContext(httptest.NewRecorder())
	other := model.NewLogOther()
	AppendRelayLogAdminInfo(untouched, nil, other)
	assert.NotContains(t, other.Snapshot()["admin_info"], "request_policy", "requests without decisions do not carry an empty record")
}

func TestUpstreamErrorInterception(t *testing.T) {
	setting := operation_setting.GetUpstreamErrorInterceptionSetting()
	saved := *setting
	t.Cleanup(func() { *setting = saved })
	configure := func(enabled, retryOnMatch bool) {
		*setting = operation_setting.UpstreamErrorInterceptionSetting{
			Enabled:      enabled,
			Keywords:     []string{"Upstream Vendor", "quota exhausted", "overloaded_error"},
			StatusCode:   http.StatusServiceUnavailable,
			Message:      "service busy",
			RetryOnMatch: retryOnMatch,
		}
	}
	upstreamJSON := func(message string, status int) *types.NewAPIError {
		return types.WithOpenAIError(types.OpenAIError{Message: message, Type: "upstream_error", Code: "x"}, status)
	}

	for _, tc := range []struct {
		name    string
		enabled bool
		err     *types.NewAPIError
		want    bool
	}{
		{name: "upstream JSON error matches case-insensitively", enabled: true, err: upstreamJSON("powered by upstream vendor", http.StatusTooManyRequests), want: true},
		{name: "upstream status error matches", enabled: true, err: types.NewOpenAIError(errors.New("Quota Exhausted for key"), types.ErrorCodeBadResponseStatusCode, http.StatusForbidden), want: true},
		{name: "keyword in the upstream error code matches", enabled: true, err: types.WithOpenAIError(types.OpenAIError{Message: "try again later", Type: "server_error", Code: "Overloaded_Error"}, http.StatusServiceUnavailable), want: true},
		{name: "keyword in the upstream Claude error type matches", enabled: true, err: types.WithClaudeError(types.ClaudeError{Type: "overloaded_error", Message: "Overloaded"}, 529), want: true},
		{name: "no keyword", enabled: true, err: upstreamJSON("rate limited", http.StatusTooManyRequests), want: false},
		{name: "disabled", enabled: false, err: upstreamJSON("upstream vendor", http.StatusTooManyRequests), want: false},
		{name: "gateway local error never matches", enabled: true, err: types.NewError(errors.New("upstream vendor"), types.ErrorCodeInvalidRequest), want: false},
		{name: "upstream gateway error with a local code matches", enabled: true, err: types.WithOpenAIError(types.OpenAIError{Message: "Upstream Vendor has no available channel", Type: "new_api_error", Code: string(types.ErrorCodeModelNotFound)}, http.StatusServiceUnavailable), want: true},
		{name: "channel error never matches", enabled: true, err: types.NewError(errors.New("upstream vendor"), types.ErrorCodeChannelNoAvailableKey), want: false},
		{name: "nil error", enabled: true, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configure(tc.enabled, false)
			assert.Equal(t, tc.want, MatchUpstreamErrorKeyword(tc.err))
		})
	}

	t.Run("replacement carries configured status and message in every client format", func(t *testing.T) {
		configure(true, false)
		intercepted := InterceptUpstreamError(upstreamJSON("upstream vendor overloaded", http.StatusTooManyRequests))
		require.NotNil(t, intercepted)
		assert.Equal(t, http.StatusServiceUnavailable, intercepted.StatusCode)
		assert.Equal(t, types.ErrorCodeBadResponse, intercepted.GetErrorCode())
		assert.Equal(t, "service busy", intercepted.ToOpenAIError().Message)
		assert.Equal(t, "service busy", intercepted.ToClaudeError().Message)
		assert.Nil(t, InterceptUpstreamError(upstreamJSON("rate limited", http.StatusTooManyRequests)))
	})

	t.Run("insufficient quota errors are replaced only when quota interception is on", func(t *testing.T) {
		quotaErrors := []*types.NewAPIError{
			types.NewErrorWithStatusCode(errors.New("user quota is not enough, remaining: $0.01"), types.ErrorCodeInsufficientUserQuota, http.StatusForbidden, types.ErrOptionWithSkipRetry(), types.ErrOptionWithNoRecordErrorLog()),
			types.NewErrorWithStatusCode(errors.New("token quota is not enough"), types.ErrorCodePreConsumeTokenQuotaFailed, http.StatusForbidden, types.ErrOptionWithSkipRetry(), types.ErrOptionWithNoRecordErrorLog()),
		}
		for _, tc := range []struct {
			name           string
			enabled        bool
			interceptQuota bool
			want           bool
		}{
			{name: "both switches on", enabled: true, interceptQuota: true, want: true},
			{name: "quota switch off", enabled: true, interceptQuota: false, want: false},
			{name: "interception off", enabled: false, interceptQuota: true, want: false},
		} {
			configure(tc.enabled, false)
			setting.InterceptQuotaErrors = tc.interceptQuota
			for _, quotaErr := range quotaErrors {
				intercepted := InterceptUpstreamError(quotaErr)
				if !tc.want {
					assert.Nil(t, intercepted, "%s: %s", tc.name, quotaErr.GetErrorCode())
					continue
				}
				require.NotNil(t, intercepted, "%s: %s", tc.name, quotaErr.GetErrorCode())
				assert.Equal(t, http.StatusServiceUnavailable, intercepted.StatusCode)
				assert.Equal(t, types.ErrorCodeBadResponse, intercepted.GetErrorCode())
				assert.Equal(t, "service busy", intercepted.ToOpenAIError().Message)
				assert.Equal(t, "service busy", intercepted.ToClaudeError().Message)
			}
		}

		configure(true, false)
		setting.InterceptQuotaErrors = true
		assert.Nil(t, InterceptUpstreamError(types.NewError(errors.New("upstream vendor"), types.ErrorCodeInvalidRequest)), "other gateway local errors are never replaced")
		assert.False(t, MatchUpstreamErrorKeyword(quotaErrors[0]), "quota errors do not take part in keyword retry decisions")
	})

	t.Run("non-JSON error body surfaces the matched keyword without the body", func(t *testing.T) {
		configure(true, false)
		resp := &http.Response{StatusCode: http.StatusBadGateway, Body: io.NopCloser(strings.NewReader("<html>Upstream Vendor gateway error secret-host</html>"))}
		apiErr := RelayErrorHandler(t.Context(), resp, false)
		assert.Equal(t, "bad response status code 502 (matched keyword: upstream vendor)", apiErr.Error())
		assert.True(t, MatchUpstreamErrorKeyword(apiErr))
	})

	t.Run("error log shows users the replacement and keeps the original for admins", func(t *testing.T) {
		configure(true, false)
		previousLogDB, previousDB, previousErrorLog := model.LOG_DB, model.DB, constant.ErrorLogEnabled
		t.Cleanup(func() {
			model.LOG_DB, model.DB, constant.ErrorLogEnabled = previousLogDB, previousDB, previousErrorLog
		})
		database, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
		require.NoError(t, err)
		sqlDB, err := database.DB()
		require.NoError(t, err)
		sqlDB.SetMaxOpenConns(1)
		t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
		require.NoError(t, database.AutoMigrate(&model.Log{}, &model.User{}))
		model.LOG_DB, model.DB, constant.ErrorLogEnabled = database, database, true

		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		ProcessChannelError(c, types.ChannelError{ChannelId: 7}, upstreamJSON("upstream vendor overloaded", http.StatusTooManyRequests), nil)

		var log model.Log
		require.NoError(t, database.First(&log).Error)
		assert.Equal(t, "status_code=503, service busy", log.Content)
		var other struct {
			StatusCode int `json:"status_code"`
			AdminInfo  struct {
				UpstreamError struct {
					StatusCode int    `json:"status_code"`
					Message    string `json:"message"`
				} `json:"upstream_error"`
			} `json:"admin_info"`
		}
		require.NoError(t, common.UnmarshalJsonStr(log.Other, &other))
		assert.Equal(t, http.StatusServiceUnavailable, other.StatusCode)
		assert.Equal(t, http.StatusTooManyRequests, other.AdminInfo.UpstreamError.StatusCode)
		assert.Equal(t, "upstream vendor overloaded", other.AdminInfo.UpstreamError.Message)
	})

	for _, tc := range []struct {
		name         string
		retryOnMatch bool
		want         PolicyDecision
	}{
		{name: "matched error stops retry by default", want: PolicyDecision{Action: "stop", Reason: "upstream_error_keyword", Source: "global"}},
		{name: "matched error follows retry rules when allowed", retryOnMatch: true, want: PolicyDecision{Action: "retry", Reason: "retry_status_matched", Source: "global"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configure(true, tc.retryOnMatch)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			assert.Equal(t, tc.want, DecideRelayRetry(c, upstreamJSON("upstream vendor overloaded", http.StatusTooManyRequests), 1))
		})
	}
}

func TestErrorKeywordRetryRules(t *testing.T) {
	previousDB, previousType, previousOptions := model.DB, common.MainDatabaseType(), common.OptionMap
	previousLogDB, previousErrorLog := model.LOG_DB, constant.ErrorLogEnabled
	previousCache, previousRetries := common.MemoryCacheEnabled, common.RetryTimes
	retrySetting := operation_setting.GetErrorKeywordRetrySetting()
	previousEnabled := retrySetting.Enabled
	previousRules, err := common.Marshal(operation_setting.ErrorKeywordRetryRules())
	require.NoError(t, err)
	t.Cleanup(func() {
		model.DB, common.OptionMap = previousDB, previousOptions
		model.LOG_DB, constant.ErrorLogEnabled = previousLogDB, previousErrorLog
		common.SetMainDatabaseType(previousType)
		common.MemoryCacheEnabled, common.RetryTimes = previousCache, previousRetries
		retrySetting.Enabled = previousEnabled
		operation_setting.LoadErrorKeywordRetryRules(string(previousRules))
	})
	database, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := database.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, database.AutoMigrate(&model.Channel{}, &model.Ability{}, &model.Option{}, &model.Log{}, &model.User{}))
	model.DB, common.OptionMap = database, map[string]string{}
	model.LOG_DB, constant.ErrorLogEnabled = database, true
	common.SetMainDatabaseType(common.DatabaseTypeSQLite)
	common.MemoryCacheEnabled, common.RetryTimes = false, 0
	for _, channel := range []*model.Channel{
		{Id: 1, Name: "primary", Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusEnabled, Group: "default", Models: "gpt-test"},
		{Id: 2, Name: "backup outside the group", Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusEnabled, Group: "vip", Models: "gpt-test"},
		{Id: 3, Name: "disabled backup", Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusManuallyDisabled, Group: "default", Models: "gpt-test"},
		{Id: 4, Name: "backup without the model", Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusEnabled, Group: "default", Models: "other-model"},
		{Id: 5, Name: "last backup", Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusEnabled, Group: "default", Models: "gpt-test"},
	} {
		require.NoError(t, channel.Insert())
	}

	t.Run("saving validates the rules before they reach the relay", func(t *testing.T) {
		for _, tc := range []struct {
			name, value, key string
			index            int
		}{
			{name: "not an array", value: `{}`, key: "Error keyword retry rules must be a JSON array of rules"},
			{name: "blank group", value: `[{"group":" ","channel_id":1,"keywords":["x"],"retry_channel_id":2}]`, key: "Rule {{index}}: choose a group", index: 1},
			{name: "missing retry channel", value: `[{"group":"default","channel_id":1,"keywords":["x"],"retry_channel_id":2},{"group":"default","channel_id":1,"keywords":["x"]}]`, key: "Rule {{index}}: choose the channel and the retry channel", index: 2},
			{name: "retry on the same channel", value: `[{"group":"default","channel_id":1,"keywords":["x"],"retry_channel_id":1}]`, key: "Rule {{index}}: the retry channel must differ from the channel", index: 1},
			{name: "only blank keywords", value: `[{"group":"default","channel_id":1,"keywords":[" ",""],"retry_channel_id":2}]`, key: "Rule {{index}}: enter at least one keyword", index: 1},
			{name: "empty retry chain", value: `[{"group":"default","channel_id":1,"keywords":["x"],"retry_channel_ids":[]}]`, key: "Rule {{index}}: choose the channel and the retry channel", index: 1},
			{name: "retry chain through the channel", value: `[{"group":"default","channel_id":1,"keywords":["x"],"retry_channel_ids":[2,1]}]`, key: "Rule {{index}}: the retry channel must differ from the channel", index: 1},
			{name: "channel twice in the retry chain", value: `[{"group":"default","channel_id":1,"keywords":["x"],"retry_channel_ids":[2,5,2]}]`, key: "Rule {{index}}: each retry channel can appear only once in the chain", index: 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				err := model.UpdateOption(operation_setting.ErrorKeywordRetryRulesOptionKey, tc.value)
				var message *common.Message
				require.ErrorAs(t, err, &message)
				assert.Equal(t, tc.key, message.Key)
				if tc.index > 0 {
					assert.Equal(t, tc.index, message.Params["index"])
				}
			})
		}
		require.NoError(t, model.UpdateOption("error_keyword_retry.enabled", "true"))
		// Rules saved before retry chains name a single retry channel.
		require.NoError(t, model.UpdateOption(operation_setting.ErrorKeywordRetryRulesOptionKey, `[
			{"group":"default","channel_id":1,"keywords":["Context Length"],"retry_channel_id":3},
			{"group":" default ","channel_id":1,"keywords":[" context length ","","quota"],"retry_channel_id":2},
			{"group":"default","channel_id":1,"keywords":["model busy"],"retry_channel_id":4},
			{"group":"default","channel_id":1,"keywords":["overloaded"],"retry_channel_ids":[3,2,5]}
		]`))
		assert.True(t, retrySetting.Enabled)
		rules := operation_setting.ErrorKeywordRetryRules()
		require.Len(t, rules, 4)
		assert.Equal(t, operation_setting.ErrorKeywordRetryRule{Group: "default", ChannelID: 1, Keywords: []string{"context length", "quota"}, RetryChannelIDs: []int{2}}, rules[1])
		assert.Equal(t, operation_setting.ErrorKeywordRetryRule{Group: "default", ChannelID: 1, Keywords: []string{"overloaded"}, RetryChannelIDs: []int{3, 2, 5}}, rules[3])
		saved, err := common.Marshal(rules[1])
		require.NoError(t, err)
		assert.JSONEq(t, `{"group":"default","channel_id":1,"keywords":["context length","quota"],"retry_channel_ids":[2]}`, string(saved), "loaded rules carry only the retry chain")
	})

	upstream := func(message string, status int, options ...types.NewAPIErrorOptions) *types.NewAPIError {
		return types.WithOpenAIError(types.OpenAIError{Message: message, Type: "invalid_request_error", Code: "upstream_code"}, status, options...)
	}
	for _, tc := range []struct {
		name      string
		group     string
		channelID int
		err       *types.NewAPIError
		setup     func(*gin.Context)
		redirect  bool
	}{
		{name: "keyword in a status outside the retry rules redirects to the first usable retry channel", group: "default", channelID: 1, err: upstream("This model's maximum CONTEXT LENGTH is 8192 tokens", http.StatusBadRequest), redirect: true},
		{name: "keyword in the error code redirects", group: "default", channelID: 1, err: types.WithOpenAIError(types.OpenAIError{Message: "slow down", Type: "requests", Code: "insufficient_quota"}, http.StatusTooManyRequests), redirect: true},
		{name: "another group keeps the retry policy", group: "vip", channelID: 1, err: upstream("context length", http.StatusBadRequest)},
		{name: "another channel keeps the retry policy", group: "default", channelID: 2, err: upstream("context length", http.StatusBadRequest)},
		{name: "error without a keyword keeps the retry policy", group: "default", channelID: 1, err: upstream("bad gateway", http.StatusBadGateway)},
		{name: "retry channel without the model is skipped", group: "default", channelID: 1, err: upstream("model busy", http.StatusServiceUnavailable)},
		{name: "error marked not retryable is never redirected", group: "default", channelID: 1, err: upstream("context length", http.StatusInternalServerError, types.ErrOptionWithSkipRetry())},
		{name: "gateway local error is never redirected", group: "default", channelID: 1, err: types.NewError(errors.New("context length"), types.ErrorCodeInvalidRequest)},
		{name: "upstream gateway error with a local code redirects", group: "default", channelID: 1, err: types.WithOpenAIError(types.OpenAIError{Message: "No available channel: context length", Type: "new_api_error", Code: string(types.ErrorCodeModelNotFound)}, http.StatusServiceUnavailable), redirect: true},
		{name: "pinned channel is never redirected", group: "default", channelID: 1, err: upstream("context length", http.StatusBadRequest), setup: func(c *gin.Context) {
			GetChannelConstraints(c).AddPin(dto.ChannelPin{ChannelId: 1, Source: dto.PinSourceToken, Rank: dto.PinRankToken, RetryMode: dto.PinRetrySingleAttempt})
		}},
		{name: "strict session is never redirected", group: "default", channelID: 1, err: upstream("context length", http.StatusBadRequest), setup: func(c *gin.Context) {
			c.Set(ginKeyChannelAffinitySkipRetry, true)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			if tc.setup != nil {
				tc.setup(c)
			}
			param := &RetryParam{Ctx: c, TokenGroup: tc.group, ModelName: "gpt-test", Retry: common.GetPointer(0)}
			decision, redirected := param.RedirectOnErrorKeyword(tc.group, tc.channelID, tc.err)
			param.IncreaseRetry()
			if !tc.redirect {
				assert.False(t, redirected)
				assert.False(t, param.CanAttempt(), "without a redirect the retry budget decides")
				return
			}
			require.True(t, redirected)
			assert.Equal(t, PolicyDecision{Action: "retry", Reason: "error_keyword_matched", Source: "error_keyword_rule"}, decision)
			assert.True(t, param.CanAttempt(), "the redirect runs even when the retry budget is used up")
			channel, group, err := CacheGetRandomSatisfiedChannel(param)
			require.NoError(t, err)
			assert.Equal(t, 2, channel.Id)
			assert.Equal(t, "default", group, "the redirect stays in the group of the failed attempt")

			decision, redirected = param.RedirectOnErrorKeyword(group, channel.Id, upstream("context length", http.StatusTooManyRequests))
			param.IncreaseRetry()
			assert.True(t, redirected)
			assert.Equal(t, PolicyDecision{Action: "stop", Reason: "error_keyword_retry_failed", Source: "error_keyword_rule"}, decision)
			assert.False(t, param.CanAttempt(), "the failure of the chain's last channel ends the request")
		})
	}

	t.Run("a redirected request walks the retry chain until it runs out", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		param := &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "gpt-test", Retry: common.GetPointer(0)}
		next := func() int {
			assert.True(t, param.CanAttempt(), "chain attempts run whatever the retry budget allows")
			channel, group, err := CacheGetRandomSatisfiedChannel(param)
			require.NoError(t, err)
			assert.Equal(t, "default", group)
			return channel.Id
		}

		decision, redirected := param.RedirectOnErrorKeyword("default", 1, upstream("model overloaded", http.StatusServiceUnavailable))
		param.IncreaseRetry()
		require.True(t, redirected)
		assert.Equal(t, PolicyDecision{Action: "retry", Reason: "error_keyword_matched", Source: "error_keyword_rule"}, decision)
		assert.Equal(t, 2, next(), "the disabled first chain channel is skipped")

		// A channel request timeout is a gateway-local error that no rule
		// matches, yet a chain channel that times out still moves on.
		timeout := types.NewErrorWithStatusCode(errors.New("channel request timed out"), types.ErrorCodeUpstreamTimeout, http.StatusGatewayTimeout)
		decision, redirected = param.RedirectOnErrorKeyword("default", 2, timeout)
		param.IncreaseRetry()
		require.True(t, redirected)
		assert.Equal(t, PolicyDecision{Action: "retry", Reason: "error_keyword_retry_next", Source: "error_keyword_rule"}, decision, "a chain channel's failure moves on without a keyword")
		assert.Equal(t, 5, next())

		decision, redirected = param.RedirectOnErrorKeyword("default", 5, upstream("model overloaded", http.StatusServiceUnavailable))
		param.IncreaseRetry()
		require.True(t, redirected)
		assert.Equal(t, PolicyDecision{Action: "stop", Reason: "error_keyword_retry_failed", Source: "error_keyword_rule"}, decision)
		assert.False(t, param.CanAttempt(), "the request stops when the chain runs out")
	})

	t.Run("an error marked not retryable ends a request on its retry chain", func(t *testing.T) {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		param := &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "gpt-test", Retry: common.GetPointer(0)}
		_, redirected := param.RedirectOnErrorKeyword("default", 1, upstream("model overloaded", http.StatusServiceUnavailable))
		require.True(t, redirected)
		param.IncreaseRetry()
		channel, _, err := CacheGetRandomSatisfiedChannel(param)
		require.NoError(t, err)

		decision, redirected := param.RedirectOnErrorKeyword("default", channel.Id, upstream("stream interrupted", http.StatusBadGateway, types.ErrOptionWithSkipRetry()))
		param.IncreaseRetry()
		require.True(t, redirected)
		assert.Equal(t, PolicyDecision{Action: "stop", Reason: "error_keyword_retry_failed", Source: "error_keyword_rule"}, decision)
		assert.False(t, param.CanAttempt())
	})

	t.Run("users read only the outcome of a redirect and admins read the redirected error in it", func(t *testing.T) {
		original := upstream("This model's maximum context length is 8192 tokens", http.StatusBadRequest)
		originalDetails := map[string]any{
			"channel_id": float64(1), "keyword": "context length", "status_code": float64(http.StatusBadRequest),
			"error_type": "openai_error", "error_code": "upstream_code", "message": "This model's maximum context length is 8192 tokens",
		}
		wantDetails := []any{originalDetails}
		// redirectedRequest runs the first attempt of a request whose error the
		// rules redirect, up to the start of the next attempt.
		redirectedRequest := func(t *testing.T, err *types.NewAPIError) (*gin.Context, *RetryParam) {
			require.NoError(t, database.Where("1 = 1").Delete(&model.Log{}).Error)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
			param := &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "gpt-test", Retry: common.GetPointer(0)}
			_, redirected := param.RedirectOnErrorKeyword("default", 1, err)
			require.True(t, redirected)
			ProcessChannelError(c, types.ChannelError{ChannelId: 1}, err, nil)
			_, _, selectErr := CacheGetRandomSatisfiedChannel(param)
			require.NoError(t, selectErr)
			return c, param
		}
		adminDetails := func(t *testing.T, other string) any {
			var parsed struct {
				AdminInfo map[string]any `json:"admin_info"`
			}
			require.NoError(t, common.UnmarshalJsonStr(other, &parsed))
			return parsed.AdminInfo["error_keyword_retry"]
		}

		t.Run("a failed retry logs only its own error", func(t *testing.T) {
			c, _ := redirectedRequest(t, original)
			ProcessChannelError(c, types.ChannelError{ChannelId: 2}, upstream("quota exceeded", http.StatusTooManyRequests), nil)
			WriteHeldErrorLog(c)

			var logs []model.Log
			require.NoError(t, database.Find(&logs).Error)
			require.Len(t, logs, 1)
			assert.Equal(t, 2, logs[0].ChannelId)
			assert.Equal(t, "status_code=429, quota exceeded", logs[0].Content)
			assert.Equal(t, wantDetails, adminDetails(t, logs[0].Other))

			userLogs, _, err := model.GetUserLogs(0, model.LogFilter{Type: model.LogTypeUnknown}, 0, 10)
			require.NoError(t, err)
			require.Len(t, userLogs, 1)
			assert.NotContains(t, userLogs[0].Other, "context length", "users never read the redirected error")
		})

		t.Run("a successful retry carries the redirected error in its log", func(t *testing.T) {
			c, _ := redirectedRequest(t, original)
			other := model.NewLogOther()
			AppendRelayLogAdminInfo(c, nil, other)
			WriteHeldErrorLog(c)

			assert.Equal(t, wantDetails, adminDetails(t, other.JSONString()))
			var count int64
			require.NoError(t, database.Model(&model.Log{}).Count(&count).Error)
			assert.Zero(t, count, "no error log is written for the redirected attempt")
		})

		t.Run("a request that ends without a later log writes the held error log once", func(t *testing.T) {
			c, _ := redirectedRequest(t, original)
			WriteHeldErrorLog(c)
			WriteHeldErrorLog(c)

			var logs []model.Log
			require.NoError(t, database.Find(&logs).Error)
			require.Len(t, logs, 1)
			assert.Equal(t, 1, logs[0].ChannelId)
			assert.Equal(t, "status_code=400, This model's maximum context length is 8192 tokens", logs[0].Content)
			assert.Nil(t, adminDetails(t, logs[0].Other))
		})

		chainHop := upstream("bad gateway", http.StatusBadGateway)
		chainHopDetails := map[string]any{
			"channel_id": float64(2), "status_code": float64(http.StatusBadGateway),
			"error_type": "openai_error", "error_code": "upstream_code", "message": "bad gateway",
		}
		overloaded := upstream("model overloaded", http.StatusServiceUnavailable)
		overloadedDetails := map[string]any{
			"channel_id": float64(1), "keyword": "overloaded", "status_code": float64(http.StatusServiceUnavailable),
			"error_type": "openai_error", "error_code": "upstream_code", "message": "model overloaded",
		}
		// chainedRequest continues a redirected request with a failure on the
		// chain's first usable channel, which moves it to the next one.
		chainedRequest := func(t *testing.T) (*gin.Context, *RetryParam) {
			c, param := redirectedRequest(t, overloaded)
			decision, redirected := param.RedirectOnErrorKeyword("default", 2, chainHop)
			require.True(t, redirected)
			require.Equal(t, "retry", decision.Action)
			ProcessChannelError(c, types.ChannelError{ChannelId: 2}, chainHop, nil)
			return c, param
		}

		t.Run("the last chain attempt's error log carries every redirected error in order", func(t *testing.T) {
			c, param := chainedRequest(t)
			channel, _, err := CacheGetRandomSatisfiedChannel(param)
			require.NoError(t, err)
			require.Equal(t, 5, channel.Id)
			ProcessChannelError(c, types.ChannelError{ChannelId: 5}, upstream("quota exceeded", http.StatusTooManyRequests), nil)
			WriteHeldErrorLog(c)

			var logs []model.Log
			require.NoError(t, database.Find(&logs).Error)
			require.Len(t, logs, 1, "users read only the last attempt's error")
			assert.Equal(t, 5, logs[0].ChannelId)
			assert.Equal(t, []any{overloadedDetails, chainHopDetails}, adminDetails(t, logs[0].Other))
		})

		t.Run("a request that ends during the chain writes only the last held error log", func(t *testing.T) {
			c, _ := chainedRequest(t)
			WriteHeldErrorLog(c)

			var logs []model.Log
			require.NoError(t, database.Find(&logs).Error)
			require.Len(t, logs, 1)
			assert.Equal(t, 2, logs[0].ChannelId)
			assert.Equal(t, "status_code=502, bad gateway", logs[0].Content)
			assert.Equal(t, []any{overloadedDetails}, adminDetails(t, logs[0].Other))
		})
	})

	t.Run("disabled rules keep the retry policy", func(t *testing.T) {
		require.NoError(t, model.UpdateOption("error_keyword_retry.enabled", "false"))
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		param := &RetryParam{Ctx: c, TokenGroup: "default", ModelName: "gpt-test", Retry: common.GetPointer(0)}
		_, redirected := param.RedirectOnErrorKeyword("default", 1, upstream("context length", http.StatusBadRequest))
		assert.False(t, redirected)
	})
}

// Automatic disabling only reacts to failures that say something about the
// channel. Errors new-api raised itself before or without an upstream answer
// never disable it, even when their text matches a disable keyword, while
// upstream credential failures and channel errors still do.
func TestShouldDisableChannelIgnoresLocalErrors(t *testing.T) {
	previousAutoDisable := common.AutomaticDisableChannelEnabled
	common.AutomaticDisableChannelEnabled = true
	t.Cleanup(func() { common.AutomaticDisableChannelEnabled = previousAutoDisable })
	upstreamKeyErr := types.WithOpenAIError(types.OpenAIError{Message: "Incorrect API key provided", Type: "invalid_request_error", Code: "invalid_api_key"}, http.StatusUnauthorized)
	for _, tc := range []struct {
		name        string
		err         *types.NewAPIError
		source      string
		wantDisable bool
		wantRetry   bool
	}{
		{name: "upstream invalid key", err: upstreamKeyErr, source: "upstream", wantDisable: true, wantRetry: true},
		{name: "upstream keyword in a 403 response", err: types.NewOpenAIError(errors.New("Permission denied"), types.ErrorCodeBadResponseStatusCode, http.StatusForbidden), source: "upstream", wantDisable: true, wantRetry: true},
		{name: "upstream keyword in an adaptor-parsed body", err: types.NewError(errors.New("Your credit balance is too low"), types.ErrorCodeBadResponseBody), source: "upstream", wantDisable: true, wantRetry: false},
		{name: "channel key error", err: types.NewError(errors.New("invalid auth"), types.ErrorCodeChannelInvalidKey), source: "channel", wantDisable: true, wantRetry: true},
		{name: "channel model mapping error", err: types.NewError(errors.New("bad mapping"), types.ErrorCodeChannelModelMappedError, types.ErrOptionWithSkipRetry()), source: "channel", wantDisable: true, wantRetry: true},
		{name: "channel request timeout", err: types.NewErrorWithStatusCode(errors.New("Permission denied"), types.ErrorCodeUpstreamTimeout, http.StatusGatewayTimeout), source: "transport", wantDisable: false, wantRetry: true},
		{name: "local 401 from request conversion", err: types.NewErrorWithStatusCode(errors.New("bad image"), types.ErrorCodeConvertRequestFailed, http.StatusUnauthorized), source: "local", wantDisable: false, wantRetry: true},
		{name: "local error carrying a disable keyword from client input", err: types.NewError(errors.New("fetch https://x.invalid/Permission denied failed"), types.ErrorCodeConvertRequestFailed), source: "local", wantDisable: false, wantRetry: true},
		{name: "override condition type mismatch", err: types.NewErrorWithStatusCode(errors.New("comparison failed for path temperature"), types.ErrorCodeInvalidRequest, http.StatusBadRequest, types.ErrOptionWithSkipRetry()), source: "local", wantDisable: false, wantRetry: false},
		{name: "local wrapper around an upstream key error", err: types.NewErrorWithStatusCode(upstreamKeyErr, types.ErrorCodeInvalidRequest, http.StatusUnauthorized), source: "upstream", wantDisable: true, wantRetry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			assert.Equal(t, tc.source, RelayErrorSource(tc.err))
			assert.Equal(t, tc.wantDisable, ShouldDisableChannel(tc.err))
			assert.Equal(t, tc.wantRetry, DecideRelayRetry(c, tc.err, 1).Action == "retry")

			c.Set("auto_ban", true)
			RecordPolicyFailure(c, 7, tc.err, DecideRelayRetry(c, tc.err, 1))
			events := RequestPolicy(c).Events()
			require.Len(t, events, 2)
			assert.Equal(t, tc.source, events[0].ErrorSource)
			wantHealth := "unchanged"
			if tc.wantDisable {
				wantHealth = "channel_disable_requested"
			}
			assert.Equal(t, wantHealth, events[1].Health, "the logged health matches the disable decision")
		})
	}
}
