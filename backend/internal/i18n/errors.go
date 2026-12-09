package i18n

import "errors"

// Error 是可本地化的业务错误：Code 进 catalog，Params 填占位符，Err 保留原始技术细节。
// 深层服务可以继续返回中文 fmt.Errorf；HTTP 出口用 Wrap 加语义码后即可给英文用户
// 一个英文摘要，同时中文用户仍能看到原始细节。
type Error struct {
	Code   string
	Params map[string]any
	Err    error
}

func (e *Error) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return e.Code
}

func (e *Error) Unwrap() error { return e.Err }

// E 构造只有语义码的错误。
func E(code string, params map[string]any) error {
	return &Error{Code: code, Params: params}
}

// Wrap 给现有错误加语义码；err 为 nil 时返回 nil。
func Wrap(err error, code string, params map[string]any) error {
	if err == nil {
		return nil
	}
	return &Error{Code: code, Params: params, Err: err}
}

// Coded 提取结构化错误。
func Coded(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// Localize 把错误转成当前语言文案；没有语义码时保留原文。
func Localize(loc Locale, err error) string {
	if err == nil {
		return ""
	}
	if e, ok := Coded(err); ok {
		return T(loc, e.Code, e.Params)
	}
	return err.Error()
}

// LocalizeDetail 在语义摘要后追加原始细节；英文界面下隐藏含中文的细节，
// 避免出现“英文摘要 + 中文报错”的半截界面。中文界面/英文技术错误照常追加。
func LocalizeDetail(loc Locale, err error) string {
	if err == nil {
		return ""
	}
	if e, ok := Coded(err); ok {
		return AppendDetail(loc, T(loc, e.Code, e.Params), errText(e.Err))
	}
	return err.Error()
}

// Detail 返回可展示的技术细节；英文界面下含中文的细节返回空，避免半截语言界面。
func Detail(loc Locale, detail string) string {
	if loc != ZH && HasCJK(detail) {
		return ""
	}
	return detail
}

// AppendDetail 追加技术细节。
func AppendDetail(loc Locale, summary, detail string) string {
	if detail == "" || detail == summary {
		return summary
	}
	if loc != ZH && HasCJK(detail) {
		return summary
	}
	if summary == "" {
		return detail
	}
	return summary + ": " + detail
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
