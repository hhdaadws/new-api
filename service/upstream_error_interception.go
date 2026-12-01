package service

import (
	"errors"
	"strings"

	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
)

// gatewayLocalErrorCodes are produced by the gateway itself rather than read
// from an upstream response, so upstream error interception never rewrites them.
// Use isGatewayLocalError: an upstream that is itself a gateway answers with
// the same codes.
var gatewayLocalErrorCodes = map[types.ErrorCode]struct{}{
	types.ErrorCodeInvalidRequest:             {},
	types.ErrorCodeSensitiveWordsDetected:     {},
	types.ErrorCodeCountTokenFailed:           {},
	types.ErrorCodeModelPriceError:            {},
	types.ErrorCodeInvalidApiType:             {},
	types.ErrorCodeJsonMarshalFailed:          {},
	types.ErrorCodeGetChannelFailed:           {},
	types.ErrorCodeGenRelayInfoFailed:         {},
	types.ErrorCodeReadRequestBodyFailed:      {},
	types.ErrorCodeConvertRequestFailed:       {},
	types.ErrorCodeAccessDenied:               {},
	types.ErrorCodeBadRequestBody:             {},
	types.ErrorCodeModelNotFound:              {},
	types.ErrorCodeQueryDataError:             {},
	types.ErrorCodeUpdateDataError:            {},
	types.ErrorCodeInsufficientUserQuota:      {},
	types.ErrorCodePreConsumeTokenQuotaFailed: {},
	types.ErrorCodeUpstreamTimeout:            {},
}

// isGatewayLocalError reports whether err is one of the gateway's own errors.
// The code alone is not enough: an upstream gateway of the same kind answers
// with codes such as model_not_found, and the parsed upstream error keeps its
// code but carries an upstream error type.
func isGatewayLocalError(err *types.NewAPIError) bool {
	if err.GetErrorType() != types.ErrorTypeNewAPIError {
		return false
	}
	_, local := gatewayLocalErrorCodes[err.GetErrorCode()]
	return local
}

// matchUpstreamErrorKeywordText reports the first configured keyword found in
// text, or "" when interception is disabled or nothing matches.
func matchUpstreamErrorKeywordText(text string) string {
	setting := operation_setting.GetUpstreamErrorInterceptionSetting()
	if !setting.Enabled || len(setting.Keywords) == 0 || text == "" {
		return ""
	}
	found, words := AcSearch(strings.ToLower(text), setting.Keywords, true)
	if !found || len(words) == 0 {
		return ""
	}
	return words[0]
}

// MatchUpstreamErrorKeyword reports whether an upstream error contains one of
// the configured interception keywords. Gateway-local errors never match.
func MatchUpstreamErrorKeyword(err *types.NewAPIError) bool {
	if err == nil {
		return false
	}
	code := err.GetErrorCode()
	if types.IsChannelError(err) || IsViolationFeeCode(code) {
		return false
	}
	if isGatewayLocalError(err) {
		return false
	}
	// Clients receive the type and code of an upstream error along with its
	// message, and error keyword retry rules match the code too, so a keyword
	// in any of them intercepts the error.
	openAIError := err.ToOpenAIError()
	text := err.Error()
	if openAIError.Message != text {
		text += "\n" + openAIError.Message
	}
	text += "\n" + openAIError.Type + "\n" + string(code)
	return matchUpstreamErrorKeywordText(text) != ""
}

// InterceptUpstreamError returns the configured replacement for an upstream
// error that matches an interception keyword, or for an insufficient user or
// token quota error when quota errors are intercepted too; otherwise nil.
// The replacement is a fresh error because SetMessage does not change what
// clients see for upstream OpenAI/Claude errors.
func InterceptUpstreamError(err *types.NewAPIError) *types.NewAPIError {
	setting := operation_setting.GetUpstreamErrorInterceptionSetting()
	code := err.GetErrorCode()
	quotaError := code == types.ErrorCodeInsufficientUserQuota || code == types.ErrorCodePreConsumeTokenQuotaFailed
	if !MatchUpstreamErrorKeyword(err) && !(setting.Enabled && setting.InterceptQuotaErrors && quotaError) {
		return nil
	}
	statusCode := setting.StatusCode
	if statusCode < 400 || statusCode > 599 {
		statusCode = operation_setting.DefaultUpstreamErrorInterceptionStatusCode
	}
	message := strings.TrimSpace(setting.Message)
	if message == "" {
		message = operation_setting.DefaultUpstreamErrorInterceptionMessage
	}
	return types.NewErrorWithStatusCode(errors.New(message), types.ErrorCodeBadResponse, statusCode, types.ErrOptionWithSkipRetry())
}
