package operation_setting

import (
	"slices"
	"strings"
	"sync/atomic"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/setting/config"
)

// ErrorKeywordRetryRule moves a failed attempt along a retry chain when the
// attempt ran on ChannelID in Group and its error contains any of Keywords,
// ignoring case. The next attempts run on RetryChannelIDs in order, one after
// each failure, until one succeeds or the chain runs out.
type ErrorKeywordRetryRule struct {
	Group           string   `json:"group"`
	ChannelID       int      `json:"channel_id"`
	Keywords        []string `json:"keywords"`
	RetryChannelIDs []int    `json:"retry_channel_ids"`
	// RetryChannelID is the single retry channel of rules saved before retry
	// chains. Parsing moves it into RetryChannelIDs, so loaded rules never
	// carry it.
	RetryChannelID int `json:"retry_channel_id,omitempty"`
}

type ErrorKeywordRetrySetting struct {
	Enabled bool `json:"enabled"`
	// Rules backs the option defaults and is replaced while the option map
	// is locked. Relays read ErrorKeywordRetryRules instead.
	Rules []ErrorKeywordRetryRule `json:"rules"`
}

const ErrorKeywordRetryRulesOptionKey = "error_keyword_retry.rules"

var errorKeywordRetrySetting = ErrorKeywordRetrySetting{
	Enabled: false,
	Rules:   []ErrorKeywordRetryRule{},
}

// errorKeywordRetryRules is the rule list the relay reads. Loading an option
// value swaps in a new list, so a relay never reads one that is being decoded.
var errorKeywordRetryRules atomic.Pointer[[]ErrorKeywordRetryRule]

func init() {
	config.GlobalConfig.Register("error_keyword_retry", &errorKeywordRetrySetting)
}

func GetErrorKeywordRetrySetting() *ErrorKeywordRetrySetting {
	return &errorKeywordRetrySetting
}

// ErrorKeywordRetryRules returns the saved rules in their configured order.
// Callers must not modify the result.
func ErrorKeywordRetryRules() []ErrorKeywordRetryRule {
	if rules := errorKeywordRetryRules.Load(); rules != nil {
		return *rules
	}
	return nil
}

// LoadErrorKeywordRetryRules replaces the rules with a saved option value. A
// value that fails validation loads no rules, so no request is redirected by
// a rule the administrator never saved.
func LoadErrorKeywordRetryRules(value string) {
	rules, err := ParseErrorKeywordRetryRules(value)
	if err != nil {
		common.SysError(common.LogText("failed to load error keyword retry rules: %s", err.Error()))
		rules = []ErrorKeywordRetryRule{}
	}
	errorKeywordRetrySetting.Rules = rules
	errorKeywordRetryRules.Store(&rules)
}

// ParseErrorKeywordRetryRules decodes and checks a rules option value. Group
// names and keywords are trimmed, blank keywords are dropped, and the retry
// channel of a rule saved before retry chains becomes a one-channel chain.
func ParseErrorKeywordRetryRules(value string) ([]ErrorKeywordRetryRule, error) {
	var rules []ErrorKeywordRetryRule
	if err := common.UnmarshalJsonStr(value, &rules); err != nil {
		return nil, common.NewMessage("Error keyword retry rules must be a JSON array of rules")
	}
	for i := range rules {
		rule := &rules[i]
		position := map[string]any{"index": i + 1}
		rule.Group = strings.TrimSpace(rule.Group)
		if rule.Group == "" {
			return nil, common.NewMessage("Rule {{index}}: choose a group", position)
		}
		if len(rule.RetryChannelIDs) == 0 && rule.RetryChannelID != 0 {
			rule.RetryChannelIDs = []int{rule.RetryChannelID}
		}
		rule.RetryChannelID = 0
		if rule.ChannelID <= 0 || len(rule.RetryChannelIDs) == 0 || slices.ContainsFunc(rule.RetryChannelIDs, func(id int) bool { return id <= 0 }) {
			return nil, common.NewMessage("Rule {{index}}: choose the channel and the retry channel", position)
		}
		if slices.Contains(rule.RetryChannelIDs, rule.ChannelID) {
			return nil, common.NewMessage("Rule {{index}}: the retry channel must differ from the channel", position)
		}
		chain := slices.Clone(rule.RetryChannelIDs)
		slices.Sort(chain)
		if len(slices.Compact(chain)) != len(rule.RetryChannelIDs) {
			return nil, common.NewMessage("Rule {{index}}: each retry channel can appear only once in the chain", position)
		}
		keywords := make([]string, 0, len(rule.Keywords))
		for _, keyword := range rule.Keywords {
			if keyword = strings.TrimSpace(keyword); keyword != "" {
				keywords = append(keywords, keyword)
			}
		}
		if len(keywords) == 0 {
			return nil, common.NewMessage("Rule {{index}}: enter at least one keyword", position)
		}
		rule.Keywords = keywords
	}
	if rules == nil {
		rules = []ErrorKeywordRetryRule{}
	}
	return rules, nil
}

// ValidateErrorKeywordRetryOption rejects a rules value the relay could not
// apply.
func ValidateErrorKeywordRetryOption(key string, value string) error {
	if key != ErrorKeywordRetryRulesOptionKey {
		return nil
	}
	_, err := ParseErrorKeywordRetryRules(value)
	return err
}
