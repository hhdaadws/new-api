package service

import (
	"slices"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/QuantumNous/new-api/setting/ratio_setting"

	"github.com/gin-gonic/gin"
)

// errorKeywordRetry is the retry chain an error keyword retry rule chose for a
// request. Each attempt after the redirect runs on the next usable channel of
// the chain, in the group of the attempt that matched the rule.
type errorKeywordRetry struct {
	chain []int
	group string
	// keywords are the rule's keywords, recorded with the errors of later hops.
	keywords []string
	// next indexes the first chain channel not yet tried or skipped.
	next int
	// pending is the channel of the next attempt until that attempt starts.
	pending *model.Channel
}

// keywordRetryLog holds the error logs of attempts that an error keyword retry
// rule moved along its retry chain. Users read only the log of the request's
// last attempt, so administrators find these errors, in attempt order, in the
// admin details of that log rather than in logs of their own.
type keywordRetryLog struct {
	attempts []*heldAttemptLog
	// awaitingRetry lasts from a redirect until the next attempt starts. A log
	// built meanwhile is the redirected attempt's own error log, which is held
	// too, so it must not carry the earlier errors.
	awaitingRetry bool
	done          bool
}

type heldAttemptLog struct {
	err     *types.NewAPIError
	details map[string]any
	// other and write record the attempt's own error log. They are set only
	// when ProcessChannelError held that log.
	other *model.LogOther
	write func()
}

// heldKeywordRetryDetails lists the admin details of the attempts whose error
// logs were held, in attempt order.
func heldKeywordRetryDetails(attempts []*heldAttemptLog) []map[string]any {
	details := make([]map[string]any, 0, len(attempts))
	for _, attempt := range attempts {
		if attempt.write != nil {
			details = append(details, attempt.details)
		}
	}
	return details
}

// redirectErrorLog records that the attempt which failed with err on channelID
// moves to another channel, so ProcessChannelError holds its error log.
func (s *RequestPolicyState) redirectErrorLog(channelID int, err *types.NewAPIError, keyword string) {
	details := map[string]any{
		"channel_id":  channelID,
		"status_code": err.StatusCode,
		"error_type":  err.GetErrorType(),
		"error_code":  err.GetErrorCode(),
		"message":     err.MaskSensitiveError(),
	}
	if keyword != "" {
		details["keyword"] = keyword
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.keywordRetryLog == nil {
		s.keywordRetryLog = &keywordRetryLog{}
	}
	s.keywordRetryLog.attempts = append(s.keywordRetryLog.attempts, &heldAttemptLog{err: err, details: details})
	s.keywordRetryLog.awaitingRetry = true
}

// holdErrorLog keeps an attempt's error log instead of writing it when an error
// keyword retry rule redirected that attempt's error. It reports whether the
// log was kept.
func (s *RequestPolicyState) holdErrorLog(err *types.NewAPIError, other *model.LogOther, write func()) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	held := s.keywordRetryLog
	if held == nil || held.done || len(held.attempts) == 0 {
		return false
	}
	attempt := held.attempts[len(held.attempts)-1]
	if attempt.err != err || attempt.write != nil {
		return false
	}
	attempt.other, attempt.write = other, write
	return true
}

// attachHeldErrorLog adds the held errors of redirected attempts to the admin
// details of the log written after them.
func (s *RequestPolicyState) attachHeldErrorLog(other *model.LogOther) {
	s.mu.Lock()
	defer s.mu.Unlock()
	held := s.keywordRetryLog
	if other == nil || held == nil || held.done || held.awaitingRetry {
		return
	}
	details := heldKeywordRetryDetails(held.attempts)
	if len(details) == 0 {
		return
	}
	held.done = true
	other.SetAdmin("error_keyword_retry", details)
}

// WriteHeldErrorLog writes the error log of the last redirected attempt when the
// request ended without a later log to carry the held errors, so the failure is
// still logged. That log carries the errors of the attempts before it. It runs
// once at the end of each request.
func WriteHeldErrorLog(c *gin.Context) {
	state := RequestPolicy(c)
	state.mu.Lock()
	held := state.keywordRetryLog
	if held == nil || held.done {
		state.mu.Unlock()
		return
	}
	var attempts []*heldAttemptLog
	for _, attempt := range held.attempts {
		if attempt.write != nil {
			attempts = append(attempts, attempt)
		}
	}
	if len(attempts) == 0 {
		state.mu.Unlock()
		return
	}
	held.done = true
	last := attempts[len(attempts)-1]
	if earlier := heldKeywordRetryDetails(attempts[:len(attempts)-1]); len(earlier) > 0 {
		last.other.SetAdmin("error_keyword_retry", earlier)
	}
	state.mu.Unlock()
	last.write()
}

// CanAttempt reports whether a retry loop may run another attempt. After an
// error keyword retry redirect, attempts run only on the rule's retry chain,
// whatever the retry budget allows.
func (p *RetryParam) CanAttempt() bool {
	if p.keywordRetry != nil {
		return p.keywordRetry.pending != nil
	}
	return p.GetRetry() <= common.RetryTimes
}

// takeKeywordRetryChannel hands the next attempt the channel an error keyword
// retry redirect chose for it, or reports false when no redirect is pending.
func (p *RetryParam) takeKeywordRetryChannel() (*model.Channel, string, bool) {
	redirect := p.keywordRetry
	if redirect == nil || redirect.pending == nil {
		return nil, "", false
	}
	channel := redirect.pending
	redirect.pending = nil
	state := RequestPolicy(p.Ctx)
	state.mu.Lock()
	if state.keywordRetryLog != nil {
		state.keywordRetryLog.awaitingRetry = false
	}
	state.mu.Unlock()
	return channel, redirect.group, true
}

// nextKeywordRetryChannel returns the first channel of chain, from index from,
// that can serve the request, and the index after it. Missing or disabled
// channels and channels that cannot serve the request are skipped.
func (p *RetryParam) nextKeywordRetryChannel(chain []int, from int, filters []dto.ChannelFilter) (*model.Channel, int) {
	normalized := ratio_setting.RoutingMatchModelName(p.ModelName)
	for i := from; i < len(chain); i++ {
		target, cacheErr := model.CacheGetChannel(chain[i])
		usable := cacheErr == nil && target.Status == common.ChannelStatusEnabled
		if usable {
			// A retry channel may sit outside the group, so check its own
			// model list the way the channel cache indexes it.
			models := target.GetModels()
			usable = slices.Contains(models, p.ModelName) ||
				(normalized != "" && normalized != p.ModelName && slices.Contains(models, normalized))
		}
		if usable {
			usable, _ = model.ChannelSatisfiesFilters(target, p.ModelName, filters)
		}
		if usable {
			return target, i + 1
		}
		logger.LogWarn(p.Ctx, common.LogText("error keyword retry skipped: retry channel #%d is missing, disabled, or cannot serve model %s", chain[i], p.ModelName))
	}
	return nil, len(chain)
}

// RedirectOnErrorKeyword applies the error keyword retry rules to an attempt
// that failed on channelID in group. When it reports true, the returned
// decision replaces the retry policy's decision for that attempt.
//
// The first rule for the group and channel whose keyword appears in the error,
// and whose retry chain has a channel that can serve the request, sends the
// next attempt to that channel even when the status code rules or the retry
// budget would stop. From then on the request runs only on the chain: each
// failure moves to the next usable chain channel, whatever its error says, and
// the request stops with the last error when the chain runs out.
//
// Rules never override a pinned channel, a strict session, a gateway-local
// error, or an error the gateway marked as not retryable, such as a response
// that already reached the client; such an error also ends a request on its
// chain, except a channel request timeout, which moves on like any failure.
// A nil err matches no rule but still ends a redirected request.
//
// The redirected errors' logs are held for the log of the last attempt; see
// keywordRetryLog.
func (p *RetryParam) RedirectOnErrorKeyword(group string, channelID int, err *types.NewAPIError) (PolicyDecision, bool) {
	redirect := p.keywordRetry
	blocked := err == nil || !operation_setting.GetErrorKeywordRetrySetting().Enabled ||
		types.IsSkipRetryError(err) || ShouldSkipRetryAfterChannelAffinityFailure(p.Ctx)
	if !blocked {
		code := err.GetErrorCode()
		_, local := gatewayLocalErrorCodes[code]
		// A channel request timeout is the gateway's own error, so it never
		// matches a rule, but on a retry chain it is a failure like any other.
		blocked = local && (redirect == nil || code != types.ErrorCodeUpstreamTimeout)
	}
	constraints := GetChannelConstraints(p.Ctx)
	if !blocked {
		_, blocked, _ = constraints.ResolvedPin()
	}
	if blocked {
		if redirect != nil {
			return PolicyDecision{Action: "stop", Reason: "error_keyword_retry_failed", Source: "error_keyword_rule"}, true
		}
		return PolicyDecision{}, false
	}
	// Match what the error log shows as well as the raw message and the code.
	text := strings.ToLower(err.ErrorWithStatusCode() + "\n" + err.MaskSensitiveError() + "\n" + string(err.GetErrorCode()))

	if redirect != nil {
		target, next := p.nextKeywordRetryChannel(redirect.chain, redirect.next, constraints.Filters)
		redirect.next = next
		if target == nil {
			return PolicyDecision{Action: "stop", Reason: "error_keyword_retry_failed", Source: "error_keyword_rule"}, true
		}
		redirect.pending = target
		keyword := ""
		if found, words := AcSearch(text, redirect.keywords, true); found {
			keyword = words[0]
		}
		RequestPolicy(p.Ctx).redirectErrorLog(channelID, err, keyword)
		logger.LogInfo(p.Ctx, common.LogText("error keyword retry: channel #%d failed, retrying on channel #%d of the retry chain", channelID, target.Id))
		return PolicyDecision{Action: "retry", Reason: "error_keyword_retry_next", Source: "error_keyword_rule"}, true
	}

	for _, rule := range operation_setting.ErrorKeywordRetryRules() {
		if rule.Group != group || rule.ChannelID != channelID {
			continue
		}
		found, words := AcSearch(text, rule.Keywords, true)
		if !found {
			continue
		}
		target, next := p.nextKeywordRetryChannel(rule.RetryChannelIDs, 0, constraints.Filters)
		if target == nil {
			continue
		}
		p.keywordRetry = &errorKeywordRetry{chain: rule.RetryChannelIDs, group: group, keywords: rule.Keywords, next: next, pending: target}
		RequestPolicy(p.Ctx).redirectErrorLog(channelID, err, words[0])
		logger.LogInfo(p.Ctx, common.LogText("error keyword retry: channel #%d error matched %q, retrying on channel #%d", channelID, words[0], target.Id))
		return PolicyDecision{Action: "retry", Reason: "error_keyword_matched", Source: "error_keyword_rule"}, true
	}
	return PolicyDecision{}, false
}
