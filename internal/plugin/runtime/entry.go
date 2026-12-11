package runtime

import (
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/tsx/pkg"
)

const (
	// EntryInfoMethod 返回本次打开的入口 code、静态参数与内容输入；只读自身
	// 身份，不涉及其他能力。
	EntryInfoMethod = "plugin.entry"
)

type entryInfo struct {
	Code   string            `json:"code"`
	Params map[string]string `json:"params,omitempty"`
	Input  *entryInputJSON   `json:"input,omitempty"`
}

// newEntryHost 为多入口或内容匹配打开的插件提供最小 Host。
// 只注册 plugin.entry 一个只读方法；其余 Host 能力仍然不可达。
func newEntryHost(code string, params map[string]string, input *EntryInput) (*core.Host, *pkg.Capabilities) {
	host := core.NewHost()
	info := entryInfo{Code: code, Params: params, Input: inputJSON(input)}
	host.Handle(EntryInfoMethod, func(call *core.HostCall) {
		call.Resolve(info)
	})

	return host, &pkg.Capabilities{Host: []string{EntryInfoMethod}}
}