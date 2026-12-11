package dubi

import (
	"errors"

	. "github.com/dubi-project/dubi-go/base"
	"github.com/dubi-project/dubi-go/internal/client"
)

// DUBI public error codes become built-in statuses named "dubi.<code>".
// Business code distinguishes them with res.Status(), never by parsing text.
var (
	resNotConnected   = Result(1, "dubi.not_connected", "未连接 DUBI：请设置 DUBI_ENDPOINT 和 DUBI_TOKEN")
	resConnectInvalid = Result(1, "dubi.connect_invalid", "DUBI 连接设置无效：%v")
	resDubiError      = Result(1, "dubi.error", "DUBI 请求失败：%v")
	resOutcomeUnknown = Result(1, "dubi.outcome_unknown", "DUBI 写入结果未知，请用同一请求重发")
	resNothingToSend  = Result(1, "dubi.nothing_to_resend", "没有需要重发的写入")
)

var dubiStatuses = map[string]Res{}

func init() {
	for code, text := range map[string]string{
		"invalid_request":     "DUBI 请求无效",
		"unauthorized":        "DUBI Token 无效或已撤销",
		"forbidden":           "DUBI Token 无权执行该操作",
		"not_found":           "DUBI 资源不存在",
		"version_conflict":    "DUBI 数据版本已变化",
		"request_id_reused":   "同一请求 ID 被用于不同内容",
		"quota_exceeded":      "DUBI 租户配额已用尽",
		"too_large":           "DUBI 请求超过大小限制",
		"busy":                "DUBI 繁忙，请稍后重试",
		"unavailable":         "DUBI 暂不可用，请稍后重试",
		"contention":          "DUBI 写入冲突过多，请稍后重试",
		"not_integer":         "DUBI 值不是整数",
		"integer_overflow":    "DUBI 整数溢出",
		"cachebase_not_found": "DUBI Cachebase 不存在",
		"internal_error":      "DUBI 内部错误",
	} {
		dubiStatuses[code] = Result(1, "dubi."+code, text)
	}
	dubiStatuses["outcome_unknown"] = resOutcomeUnknown
}

// dubiResult converts a protocol failure into a Res. A write that may have
// committed is always dubi.outcome_unknown and retriable: resend it with the
// same request ID. Busy/unavailable answers are retriable; definitive
// rejections such as version conflicts are not.
func dubiResult(err error) Res {
	if err == nil {
		return OK
	}
	var failure *client.Error
	if !errors.As(err, &failure) {
		return resDubiError.With(err.Error())
	}
	if failure.Uncertain {
		return resOutcomeUnknown.Retry()
	}
	res, known := dubiStatuses[failure.Code]
	if !known {
		res = resDubiError.With(failure.Error())
	}
	if failure.Status == 429 || failure.Status == 503 || failure.Status == 0 {
		res = res.Retry()
	}
	return res
}
